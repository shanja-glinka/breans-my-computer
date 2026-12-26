package codexappserver

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// toolUnavailable is the text a dynamic tool call answers with when the host cannot serve it.
const toolUnavailable = "tool unavailable"

// toolCallParams are the params of an item/tool/call server request.
type toolCallParams struct {
	ThreadID  string          `json:"threadId"`
	TurnID    string          `json:"turnId"`
	CallID    string          `json:"callId"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

// read dispatches the lines of the process until its stdout ends, then ends the process: a process whose stdout is gone can no
// longer be answered, and the calls waiting on it fail once wait sees the exit.
func (s *server) read() {
	defer close(s.readerDone)
	var ordinal int64
	for line := range s.sess.Lines() {
		ordinal++
		if msg, ok := parseLine(line); ok {
			if s.workIO != nil {
				s.observeWorkFrame(msg, ordinal)
			}
			s.dispatch(msg)
		}
	}
	s.stopSession()
}

func (s *server) observeWorkFrame(msg rpcMessage, ordinal int64) {
	kind := msg.Method
	if kind == "" {
		kind = "rpc_response"
	}
	var identity struct {
		TurnID string `json:"turnId"`
		Turn   struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if len(msg.Params) != 0 {
		_ = json.Unmarshal(msg.Params, &identity)
	} else if len(msg.Result) != 0 {
		_ = json.Unmarshal(msg.Result, &identity)
	}
	if identity.TurnID == "" {
		identity.TurnID = identity.Turn.ID
	}
	inputID := ""
	if kind == "rpc_response" {
		if id, valid := numericID(msg.ID); valid {
			s.pmu.Lock()
			request, tracked := s.workRequests[id]
			delete(s.workRequests, id)
			s.pmu.Unlock()
			if tracked && msg.Error == nil && identity.TurnID == request.expectedTurn {
				kind, inputID = "turn/steer", request.inputID
			}
		}
	}
	s.workIO.ObserveWorkFrame("codex", kind, string(msg.ID), inputID, identity.TurnID, ordinal)
}

func (s *server) noteWorkSteer(id int64, steer turnSteerParams) error {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	// Keep a possible late reply identifiable after the RPC waiter times out.
	if len(s.workRequests) >= 64 {
		return errors.New("unresolved Work steer responses")
	}
	s.workRequests[id] = workRequestIdentity{inputID: steer.ClientUserMessageID, expectedTurn: steer.ExpectedTurnID}
	return nil
}

// dispatch routes one line. A dynamic tool call runs in its own goroutine, any other server request is answered at once, a
// notification is reduced and queued, and a response is matched to its call. None of these waits for a consumer of Events.
func (s *server) dispatch(msg rpcMessage) {
	switch {
	case msg.Method != "" && hasID(msg.ID):
		if msg.Method == "item/tool/call" {
			var call toolCallParams
			_ = json.Unmarshal(msg.Params, &call) // a malformed call is refused where it is served
			s.tools.Add(1)
			searchedNow := call.TurnID != "" && s.searchedTurn[call.ThreadID] == call.TurnID
			go s.serveTool(msg, s.searched[call.ThreadID], searchedNow)
			return
		}
		if !s.queueNativeApproval(msg) {
			s.answer(msg)
		}
	case msg.Method != "":
		if s.nativeNotification(msg) {
			return
		}
		if ev, ok := reduce(msg.Method, msg.Params, time.Now()); ok {
			if ev.Tool == ports.WebSearchTool {
				s.searched[ev.ThreadID] = true
				if ev.TurnID != "" {
					s.searchedTurn[ev.ThreadID] = ev.TurnID
				}
			}
			s.queue.push(ev)
			if ev.Kind == ports.AgentTurnCompleted {
				s.images.done(ev.ThreadID)
			}
		} else if msg.Method == "item/completed" {
			var n itemNotice
			if json.Unmarshal(msg.Params, &n) == nil {
				if ev, ok := s.images.completed(n); ok {
					s.queue.push(ev)
				}
			}
		}
	case hasID(msg.ID):
		s.resolve(msg)
	}
}

// resolve hands a response to the call that waits for its id. A response no call waits for (its call ended first) is dropped.
func (s *server) resolve(msg rpcMessage) {
	id, ok := numericID(msg.ID)
	if !ok {
		return
	}
	s.pmu.Lock()
	ch, found := s.pending[id]
	if found {
		delete(s.pending, id)
	}
	s.pmu.Unlock()
	if !found {
		return
	}
	ch <- callResult{result: msg.Result, rpc: msg.Error}
}

// answer replies to a server request the host does not serve with a decline, a denial or an error. The host is unattended: no
// approval is granted, no user input is given, and no ChatGPT token or attestation is produced.
func (s *server) answer(msg rpcMessage) {
	if s.workIO != nil {
		// The protected channel admits only a registered native tool reply.
		return
	}
	reply := rpcReply{ID: msg.ID}
	switch msg.Method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		reply.Result = map[string]string{"decision": "decline"}
	case "execCommandApproval", "applyPatchApproval":
		reply.Result = map[string]string{"decision": "denied"}
	case "item/permissions/requestApproval":
		reply.Result = map[string]any{"permissions": map[string]any{}}
	case "item/tool/requestUserInput":
		reply.Result = map[string]any{"answers": map[string]any{}}
	case "mcpServer/elicitation/request":
		reply.Result = map[string]string{"action": "decline"}
	default:
		reply.Error = &rpcError{Code: codeMethodNotFound, Message: "method not supported by the host"}
	}
	// The reply holds only constant shapes and the id the server sent, so it always encodes.
	raw, _ := json.Marshal(reply)
	_ = s.write(raw)
}

// serveTool runs one dynamic tool call through the host's handler and writes its answer. A missing handler, a refused or
// unreadable call and a panic all answer success false, so every item/tool/call request is answered.
func (s *server) serveTool(msg rpcMessage, searched, searchedNow bool) {
	defer s.tools.Done()
	if s.workIO != nil {
		s.serveWorkTool(msg)
		return
	}
	res := s.runTool(msg, searched, searchedNow)
	reply := rpcReply{ID: msg.ID, Result: toolReply(res)}
	// The reply holds only the booleans, texts and the id the server sent, so it always encodes.
	raw, _ := json.Marshal(reply)
	_ = s.write(raw)
}

func (s *server) serveWorkTool(msg rpcMessage) {
	var call toolCallParams
	rpcID := string(msg.ID)
	if json.Unmarshal(msg.Params, &call) != nil || !s.workIO.NoteWorkTool(call.TurnID, call.CallID, rpcID) {
		return
	}
	raw, err := json.Marshal(rpcReply{ID: msg.ID, Result: toolReply(s.runTool(msg, false, false))})
	if err != nil {
		return
	}
	_ = s.writeProtected(s.toolCtx, func(_ string, size int, write func(time.Time) (int, error)) error {
		return s.workIO.WriteWorkToolReply(call.TurnID, call.CallID, rpcID, size, write)
	}, "tool_reply", string(raw))
}

// runTool calls the host's handler for one item/tool/call request; a panic of the handler is read as a refusal.
func (s *server) runTool(msg rpcMessage, searched, searchedNow bool) (res ports.ToolResult) {
	refused := ports.ToolResult{Success: false, Text: toolUnavailable}
	defer func() {
		if recover() != nil {
			res = refused
		}
	}()
	var p toolCallParams
	if json.Unmarshal(msg.Params, &p) != nil {
		return refused
	}
	if s.native != nil {
		thread, live := s.native.liveThread(p.ThreadID, p.TurnID)
		if !live || thread.root != p.ThreadID {
			return refused
		}
		if p.Tool == nativeImageTool {
			return s.runNativeImage(p, thread)
		}
	}
	if s.toolCalls == nil {
		return refused
	}
	return s.toolCalls(s.toolCtx, ports.ToolCall{
		ThreadID: p.ThreadID, TurnID: p.TurnID, CallID: p.CallID, Tool: p.Tool, Arguments: p.Arguments,
		Searched: searched, SearchedNow: searchedNow,
	})
}

// toolReply supplies text or an encoded image using the dynamic tool response schema.
func toolReply(res ports.ToolResult) map[string]any {
	if res.Success && len(res.Image) != 0 {
		if mime := nativeImageMIME(res.Image); mime != "" && len(res.Image) <= nativeImageLimit {
			return map[string]any{
				"success":      true,
				"contentItems": []map[string]string{{"type": "inputImage", "imageUrl": "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(res.Image)}},
			}
		}
		res.Success, res.Text = false, toolUnavailable
	}
	return map[string]any{
		"success":      res.Success,
		"contentItems": []map[string]string{{"type": "inputText", "text": res.Text}},
	}
}

// wait ends the server when the process has exited: it waits until the reader consumed every line the process wrote, fails the
// calls still pending, ends the event queue and then closes Done.
func (s *server) wait() {
	_ = s.sess.Wait()
	<-s.readerDone
	if s.native != nil {
		s.toolCancel()
	}
	s.pmu.Lock()
	s.exited = true
	pending := s.pending
	s.pending = make(map[int64]chan callResult)
	s.pmu.Unlock()
	for _, ch := range pending {
		ch <- callResult{err: ports.ErrServerExited}
	}
	s.queue.close()
	close(s.done)
}

// eventQueue holds the events the reader produced and the pump has not delivered yet, in order. push never blocks, so a slow
// consumer of Events cannot stop the reader from matching responses.
type eventQueue struct {
	mu     sync.Mutex
	items  []ports.AgentEvent
	closed bool
	wake   chan struct{}
}

// push appends one event to the queue.
func (q *eventQueue) push(ev ports.AgentEvent) {
	q.mu.Lock()
	q.items = append(q.items, ev)
	q.mu.Unlock()
	q.signal()
}

// close marks the queue as ended; the pump delivers what is left and then stops.
func (q *eventQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.signal()
}

// signal wakes the pump; one pending wake-up is enough, since the pump re-checks the queue.
func (q *eventQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// pump delivers the queued events to Events in order and closes Events once the queue is closed and empty. Close stops it
// early through abort, so an event nobody reads never keeps the goroutine alive.
func (s *server) pump() {
	defer close(s.pumpDone)
	defer close(s.events)
	for {
		s.queue.mu.Lock()
		if len(s.queue.items) == 0 {
			closed := s.queue.closed
			s.queue.mu.Unlock()
			if closed {
				return
			}
			<-s.queue.wake
			continue
		}
		ev := s.queue.items[0]
		s.queue.items[0] = ports.AgentEvent{}
		s.queue.items = s.queue.items[1:]
		s.queue.mu.Unlock()
		select {
		case s.events <- ev:
		case <-s.abort:
			return
		}
	}
}
