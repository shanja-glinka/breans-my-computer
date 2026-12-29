package codexappserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const (
	// eventBuffer is the capacity of the Events channel; the queue behind it is not bounded.
	eventBuffer = 256
	// turnPageSize is the number of turns read per thread/turns/list page.
	turnPageSize = 50
	// maxTurnPages bounds the pages one UserMessages call reads.
	maxTurnPages = 1000
	// reasoningEffortKey is the CLI config key of the reasoning effort; a thread effort is passed as it.
	reasoningEffortKey = "model_reasoning_effort"
)

type workRequestIdentity struct {
	inputID      string
	expectedTurn string
}

type workProcessIO interface {
	ObserveWorkFrame(provider, kind, requestID, inputID, turnID string, ordinal int64)
	NoteWorkTool(turnID, callID, rpcID string) bool
	WriteWorkToolReply(turnID, callID, rpcID string, size int, write func(time.Time) (int, error)) error
}

// server is one running `codex app-server` process and implements [ports.AgentServer]. The reader matches responses to calls
// before it queues any event, so a slow consumer of Events never delays a response; the pump delivers the queued events in the
// order the server wrote them.
type server struct {
	sess   ports.Session
	workIO workProcessIO
	images generatedImages
	native *nativeState

	toolCalls  func(ctx context.Context, call ports.ToolCall) ports.ToolResult
	toolCtx    context.Context
	toolCancel context.CancelFunc
	// tools counts the running dynamic tool calls; Close waits for them after their context is cancelled.
	tools sync.WaitGroup

	// wsem serializes the lines written to stdin (requests, notifications and answers to server requests); a channel rather than a
	// mutex, so the wait for it is bounded by the same write deadline.
	wsem chan struct{}
	// writeTimeout bounds one write to stdin, its wait for the writer included (review F09): a server that stops reading its input
	// is killed, so a full pipe never holds a caller, and every pending call then returns ErrServerExited.
	writeTimeout time.Duration
	// stalled is closed by stall: every write waiting for the writer, or about to start, gives up at once.
	stalled   chan struct{}
	stallOnce sync.Once

	nextID atomic.Int64

	// pmu guards pending and exited. A call registers under it, and the exit of the process fails every registered call.
	pmu          sync.Mutex
	pending      map[int64]chan callResult
	workRequests map[int64]workRequestIdentity
	exited       bool

	queue  eventQueue
	events chan ports.AgentEvent
	// searched are the threads that searched the web; only the reader of stdout touches it.
	searched map[string]bool
	// searchedTurn holds the last web search turn of each thread and belongs to the same reader.
	searchedTurn map[string]string

	// done closes once the process exited and the reader consumed its last line; readerDone and pumpDone close when those
	// goroutines return; abort closes in Close and stops the pump.
	done       chan struct{}
	readerDone chan struct{}
	pumpDone   chan struct{}
	abort      chan struct{}

	closeOnce sync.Once
	closeErr  error
}

var _ ports.AgentServer = (*server)(nil)

// callResult is the outcome of one call: the result of its response, the error object of it, or an error of the server.
type callResult struct {
	result json.RawMessage
	rpc    *rpcError
	err    error
}

// rpcFailure is an error response of the server to one request; its message is the server's own text. The message may quote
// what a request carried (an input of the owner), so Error never includes it: only the method and the code reach a log
// (IMPL-083 review F22); the adapter reads the message only to classify the failure.
type rpcFailure struct {
	method  string
	code    int
	message string
}

// Error implements error.
func (e *rpcFailure) Error() string {
	return fmt.Sprintf("codex app-server %s: code %d", e.method, e.code)
}

// rpcInvalidRequest is the JSON-RPC code of a request the server refused before it did anything.
const rpcInvalidRequest = -32600

// mentions reports whether the server's message contains one of the phrases, compared in lower case.
func (e *rpcFailure) mentions(phrases ...string) bool {
	msg := strings.ToLower(e.message)
	for _, p := range phrases {
		if strings.Contains(msg, p) {
			return true
		}
	}
	return false
}

// threadSpecParams are the fields thread/start and thread/resume share.
type threadSpecParams struct {
	Cwd              string         `json:"cwd,omitempty"`
	BaseInstructions string         `json:"baseInstructions,omitempty"`
	Model            string         `json:"model,omitempty"`
	Sandbox          string         `json:"sandbox,omitempty"`
	ApprovalPolicy   string         `json:"approvalPolicy,omitempty"`
	Config           map[string]any `json:"config,omitempty"`
}

// threadStartParams are the params of thread/start, which also declares the dynamic tools of the thread.
type threadStartParams struct {
	threadSpecParams
	Ephemeral    bool              `json:"ephemeral"`
	DynamicTools []dynamicToolSpec `json:"dynamicTools,omitempty"`
	Environments json.RawMessage   `json:"environments,omitempty"`
}

// threadResumeParams are the params of thread/resume; the server has no field there for dynamic tools.
type threadResumeParams struct {
	ThreadID string `json:"threadId"`
	threadSpecParams
}

// dynamicToolSpec is one entry of thread/start dynamicTools: a function tool the host serves.
type dynamicToolSpec struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// userInput is one input item of turn/start or turn/steer.
type userInput struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	Path string `json:"path,omitempty"`
}

// turnStartParams are the params of turn/start.
type turnStartParams struct {
	ThreadID            string         `json:"threadId"`
	ClientUserMessageID string         `json:"clientUserMessageId,omitempty"`
	Input               []userInput    `json:"input"`
	Model               string         `json:"model,omitempty"`
	Effort              string         `json:"effort,omitempty"`
	ApprovalPolicy      string         `json:"approvalPolicy,omitempty"`
	SandboxPolicy       *sandboxPolicy `json:"sandboxPolicy,omitempty"`
}

// turnSteerParams are the params of turn/steer, which takes the input and the expected turn only.
type turnSteerParams struct {
	ThreadID            string      `json:"threadId"`
	ExpectedTurnID      string      `json:"expectedTurnId"`
	ClientUserMessageID string      `json:"clientUserMessageId,omitempty"`
	Input               []userInput `json:"input"`
}

// turnRef names one turn of a thread.
type turnRef struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
}

// turnsListParams are the params of thread/turns/list.
type turnsListParams struct {
	ThreadID      string  `json:"threadId"`
	Cursor        *string `json:"cursor,omitempty"`
	Limit         int     `json:"limit"`
	ItemsView     string  `json:"itemsView"`
	SortDirection string  `json:"sortDirection"`
}

// turnsListResult is the response of thread/turns/list.
type turnsListResult struct {
	Data       []turnBody `json:"data"`
	NextCursor *string    `json:"nextCursor"`
}

// newServer starts the goroutines of a server over sess; the caller performs the handshake. toolCalls answers the dynamic tool
// calls of the server and may be nil.
func newServer(sess ports.Session, toolCalls func(ctx context.Context, call ports.ToolCall) ports.ToolResult, writeTimeout time.Duration, home string, owned ...workProcessIO) *server {
	return newServerWithNative(sess, toolCalls, writeTimeout, home, nil, owned...)
}

// newServerWithNative installs the approval state before the reader starts.
func newServerWithNative(sess ports.Session, toolCalls func(context.Context, ports.ToolCall) ports.ToolResult, writeTimeout time.Duration, home string, native *nativeState, owned ...workProcessIO) *server {
	if writeTimeout <= 0 {
		writeTimeout = defaultWriteTimeout
	}
	toolCtx, toolCancel := context.WithCancel(context.Background())
	s := &server{
		writeTimeout: writeTimeout,
		wsem:         make(chan struct{}, 1),
		stalled:      make(chan struct{}),
		sess:         sess,
		native:       native,
		images:       generatedImages{home: home, threads: make(map[string]bool)},
		toolCalls:    toolCalls,
		toolCtx:      toolCtx,
		toolCancel:   toolCancel,
		pending:      make(map[int64]chan callResult),
		searched:     make(map[string]bool),
		searchedTurn: make(map[string]string),
		events:       make(chan ports.AgentEvent, eventBuffer),
		done:         make(chan struct{}),
		readerDone:   make(chan struct{}),
		pumpDone:     make(chan struct{}),
		abort:        make(chan struct{}),
	}
	if len(owned) != 0 {
		s.workIO = owned[0]
		if s.workIO != nil {
			s.workRequests = make(map[int64]workRequestIdentity)
		}
	}
	s.queue.wake = make(chan struct{}, 1)
	go s.read()
	go s.wait()
	go s.pump()
	return s
}

// StartThread opens a new thread and returns its id. The dynamic tools of the spec are declared on the thread.
func (s *server) StartThread(ctx context.Context, spec ports.ThreadSpec) (string, error) {
	if err := s.validateNativeSpec(spec); err != nil {
		return "", err
	}
	if spec.GenerateImages && len(spec.DynamicTools) != 0 {
		return "", errors.New("native Codex image thread cannot expose product tools")
	}
	var res struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	params := threadStartParams{threadSpecParams: specParams(spec), Ephemeral: spec.Ephemeral, DynamicTools: dynamicSpecs(spec.DynamicTools)}
	if spec.Hands {
		params.DynamicTools = nativeSpecs(spec.DynamicTools)
	}
	if spec.GenerateImages {
		if err := s.checkImageAccount(ctx); err != nil {
			return "", err
		}
		// Codex 0.174 leaves the text-to-image tool available with no environments.
		// An explicit empty list prevents it from reading paths for image edits.
		params.Environments = json.RawMessage("[]")
	}
	if err := s.call(ctx, "thread/start", params, &res); err != nil {
		return "", err
	}
	if res.Thread.ID == "" {
		return "", errors.New("codex app-server thread/start: response without a thread id")
	}
	if spec.GenerateImages {
		s.images.admit(res.Thread.ID)
	}
	if spec.Hands {
		if err := s.registerNativeThread(ctx, res.Thread.ID, spec.Cwd); err != nil {
			return "", err
		}
	}
	return res.Thread.ID, nil
}

// ResumeThread loads a thread kept by the server with the same spec; [ports.ErrThreadNotFound] when the server does not know
// it. The dynamic tools of the spec are not sent, because thread/resume has no field for them.
func (s *server) ResumeThread(ctx context.Context, threadID string, spec ports.ThreadSpec) error {
	if err := requireIDs(threadID); err != nil {
		return err
	}
	if err := s.validateNativeSpec(spec); err != nil {
		return err
	}
	if spec.GenerateImages {
		// Recovery reads the earlier input ledger. It cannot expose another generation in that thread.
		spec.GenerateImages = false
		spec.Config = maps.Clone(spec.Config)
		if spec.Config == nil {
			spec.Config = make(map[string]any)
		}
		spec.Config["features.image_generation"] = false
	}
	err := s.call(ctx, "thread/resume", threadResumeParams{ThreadID: threadID, threadSpecParams: specParams(spec)}, nil)
	var rf *rpcFailure
	if errors.As(err, &rf) && rf.mentions("not found", "no rollout") {
		return fmt.Errorf("%w: %w", ports.ErrThreadNotFound, err)
	}
	if err == nil && spec.Hands {
		return s.registerNativeThread(ctx, threadID, spec.Cwd)
	}
	return err
}

// DeleteThread deletes a thread with its rollout and its rows in the database of the home; a thread the server does not know is already gone.
func (s *server) DeleteThread(ctx context.Context, threadID string) error {
	if err := requireIDs(threadID); err != nil {
		return err
	}
	err := s.call(ctx, "thread/delete", map[string]string{"threadId": threadID}, nil)
	if rf, ok := errors.AsType[*rpcFailure](err); ok && rf.mentions("not found", "no rollout") {
		return nil
	}
	return err
}

// StartTurn starts a turn with one user input and returns the turn id. The input carries its client id, which the server
// stores with the message (userMessage.clientId). [ports.ErrThreadNotFound] is the server's refusal of an unknown thread: no turn began.
func (s *server) StartTurn(ctx context.Context, threadID string, in ports.TurnInput) (string, error) {
	if err := requireIDs(threadID); err != nil {
		return "", err
	}
	var res struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	params := turnStartParams{ThreadID: threadID, ClientUserMessageID: in.ClientMessageID, Input: inputItems(in), Model: in.Model, Effort: in.Effort}
	if s.native != nil {
		if !s.native.canStart(threadID) {
			return "", ports.ErrThreadNotFound
		}
		params.ApprovalPolicy = nativeApprovalPolicy
		params.SandboxPolicy = &sandboxPolicy{Type: "dangerFullAccess"}
	}
	err := s.call(ctx, "turn/start", params, &res)
	// The exact answer of codex-cli 0.180.0 to a thread it does not have (checked 26 Dec 2026), given before any turn begins. A text that only
	// mentions it proves nothing.
	if rf, ok := errors.AsType[*rpcFailure](err); ok && rf.code == rpcInvalidRequest && strings.EqualFold(rf.message, "thread not found: "+threadID) {
		return "", fmt.Errorf("%w: %w", ports.ErrThreadNotFound, err)
	}
	if err != nil {
		return "", err
	}
	if res.Turn.ID == "" {
		return "", errors.New("codex app-server turn/start: response without a turn id")
	}
	return res.Turn.ID, nil
}

// SteerTurn adds one user input to the running turn expectedTurnID and returns that turn id; [ports.ErrNoActiveTurn] when that
// turn is not running ("no active turn to steer", "expected active turn id"), [ports.ErrThreadNotFound] for an unknown thread;
// any other failure is returned as it is, since the input may have arrived.
func (s *server) SteerTurn(ctx context.Context, threadID, expectedTurnID string, in ports.TurnInput) (string, error) {
	if err := requireIDs(threadID, expectedTurnID); err != nil {
		return "", err
	}
	var res struct {
		TurnID string `json:"turnId"`
	}
	params := turnSteerParams{ThreadID: threadID, ExpectedTurnID: expectedTurnID, ClientUserMessageID: in.ClientMessageID, Input: inputItems(in)}
	err := s.call(ctx, "turn/steer", params, &res)
	if rf, ok := errors.AsType[*rpcFailure](err); ok {
		// Only the server's own precondition refusals mean that the input did not join a turn (texts of codex-cli 0.174.0, checked
		// 5 Dec 2026): any other failure leaves it unknown whether the input arrived (IMPL-083 review F04).
		switch {
		case rf.mentions("no active turn to steer", "expected active turn id"):
			return "", fmt.Errorf("%w: %w", ports.ErrNoActiveTurn, err)
		case rf.mentions("thread not found"):
			return "", fmt.Errorf("%w: %w", ports.ErrThreadNotFound, err)
		}
	}
	if err != nil {
		return "", err
	}
	if res.TurnID == "" {
		return "", errors.New("codex app-server turn/steer: response without a turn id")
	}
	return res.TurnID, nil
}

// InterruptTurn stops a running turn; an ended turn is not an error. The server's texts for an ended turn are read by their
// phrases, so a turn the server reports as not running returns nil.
func (s *server) InterruptTurn(ctx context.Context, threadID, turnID string) error {
	if err := requireIDs(threadID, turnID); err != nil {
		return err
	}
	err := s.call(ctx, "turn/interrupt", turnRef{ThreadID: threadID, TurnID: turnID}, nil)
	var rf *rpcFailure
	if errors.As(err, &rf) && rf.mentions("no active turn", "not running", "not found", "already finished", "already completed") {
		return nil
	}
	return err
}

// UserMessages lists the user messages of a thread that carry a client id, with the turn each belongs to and that turn's
// status, newest last. It reads thread/turns/list with the items of every turn, which carries the server's own history (the
// items of each turn and the turn status), so a host restart can tell an input the model saw from one it never got.
func (s *server) UserMessages(ctx context.Context, threadID string) ([]ports.ThreadUserMessage, error) {
	if err := requireIDs(threadID); err != nil {
		return nil, err
	}
	var out []ports.ThreadUserMessage
	var cursor *string
	for range maxTurnPages {
		var page turnsListResult
		params := turnsListParams{ThreadID: threadID, Cursor: cursor, Limit: turnPageSize, ItemsView: "full", SortDirection: "asc"}
		if err := s.call(ctx, "thread/turns/list", params, &page); err != nil {
			return nil, err
		}
		if page.Data == nil {
			// A page without its list is no history at all: never read as one without the input (IMPL-083 review F03).
			return nil, errors.New("codex app-server thread/turns/list: response without data")
		}
		for _, turn := range page.Data {
			for _, item := range turn.Items {
				if item.Type == "userMessage" && item.ClientID != nil && *item.ClientID != "" {
					out = append(out, ports.ThreadUserMessage{ClientMessageID: *item.ClientID, TurnID: turn.ID, TurnStatus: turn.Status})
				}
			}
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			return out, nil
		}
		if cursor != nil && *cursor == *page.NextCursor {
			return nil, errors.New("codex app-server thread/turns/list: cursor did not advance")
		}
		next := *page.NextCursor
		cursor = &next
	}
	return nil, errors.New("codex app-server thread/turns/list: too many pages")
}

// ReadInputHistory reads client IDs and turn status without resuming the thread or supplying its configuration.
func (s *server) ReadInputHistory(ctx context.Context, threadID, _ string) ([]ports.ThreadUserMessage, error) {
	return s.UserMessages(ctx, threadID)
}

// SupportsProtectedWrites reports whether this app-server's stdin exposes deadline-bound writes.
func (s *server) SupportsProtectedWrites() bool {
	_, ok := s.sess.(ports.SessionDeadlineWriter)
	return ok
}

// Events delivers the notifications of all threads, in the order the server wrote them. It is closed when the process exited
// and the queued events were delivered, or when Close ran.
func (s *server) Events() <-chan ports.AgentEvent {
	return s.events
}

// Done is closed when the process has exited.
func (s *server) Done() <-chan struct{} {
	return s.done
}

// Close ends the process and waits for it: nothing is sent, the process is killed, and the server's goroutines and running
// dynamic tool calls (whose context is cancelled here) finish before Close returns. A session that implements
// [ports.SessionFinalizer] is finalized after the kill, and its error is returned.
func (s *server) Close() error {
	if s.native != nil {
		if err := s.stopNativeTree(); err != nil {
			return err
		}
	}
	s.closeOnce.Do(func() {
		close(s.abort)
		s.toolCancel()
		if s.native == nil {
			s.sess.Kill()
		}
		<-s.done
		<-s.pumpDone
		s.tools.Wait()
		if f, ok := s.sess.(ports.SessionFinalizer); ok {
			s.closeErr = f.Finalize()
		}
	})
	return s.closeErr
}

// call sends one request and waits for its response. ctx bounds the wait only; the request is already on the wire when ctx ends,
// and its late response is dropped by the reader.
func (s *server) call(ctx context.Context, method string, params, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-s.done:
		return ports.ErrServerExited
	default:
	}
	id := s.nextID.Add(1)
	raw, err := json.Marshal(rpcRequest{ID: &id, Method: method, Params: params})
	if err != nil {
		return fmt.Errorf("codex app-server %s: encode: %w", method, err)
	}
	ch := make(chan callResult, 1)
	if err := s.register(id, ch); err != nil {
		return err
	}
	if steer, ok := params.(turnSteerParams); ok && s.workIO != nil {
		if err := s.noteWorkSteer(id, steer); err != nil {
			s.unregister(id)
			return err
		}
	}
	write := s.write
	if guard, ok := ctx.(interface {
		LoopWrite(string, int, func(time.Time) (int, error)) error
	}); ok {
		switch method {
		case "thread/start", "thread/resume", "turn/start", "turn/steer":
			write = func(raw []byte) error {
				return s.writeProtected(ctx, guard.LoopWrite, strings.Replace(method, "/", "_", 1), string(raw))
			}
		}
	}
	if err := write(raw); err != nil {
		s.unregister(id)
		return fmt.Errorf("%w: write %s: %w", ports.ErrServerExited, method, err)
	}
	select {
	case res := <-ch:
		return res.decode(method, out)
	case <-ctx.Done():
		s.unregister(id)
		return ctx.Err()
	}
}

// notify sends one notification, which has no response.
func (s *server) notify(method string, params any) error {
	raw, err := json.Marshal(rpcRequest{Method: method, Params: params})
	if err != nil {
		return fmt.Errorf("codex app-server %s: encode: %w", method, err)
	}
	if err := s.write(raw); err != nil {
		return fmt.Errorf("%w: write %s: %w", ports.ErrServerExited, method, err)
	}
	return nil
}

// decode turns the outcome of a call into the value of out or into its error.
func (r callResult) decode(method string, out any) error {
	switch {
	case r.err != nil:
		return r.err
	case r.rpc != nil:
		return &rpcFailure{method: method, code: r.rpc.Code, message: r.rpc.Message}
	case out != nil && (len(r.result) == 0 || string(r.result) == "null"):
		// A request that expects a result is never read as an empty answer: a history without a result is not proof that an
		// input never arrived (IMPL-083 review F03).
		return fmt.Errorf("codex app-server %s: response without a result", method)
	case out != nil:
		if err := json.Unmarshal(r.result, out); err != nil {
			return fmt.Errorf("codex app-server %s: decode result: %w", method, err)
		}
	}
	return nil
}

// register records a call that waits for the response with id; a server that already exited refuses it.
func (s *server) register(id int64, ch chan callResult) error {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	if s.exited {
		return ports.ErrServerExited
	}
	s.pending[id] = ch
	return nil
}

// unregister forgets a call whose context ended.
func (s *server) unregister(id int64) {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	delete(s.pending, id)
}

// write sends one encoded line to stdin; the lines of the requests, the notifications and the answers never interleave. One
// deadline of writeTimeout bounds the wait for the writer and the write itself (review F09, F1B-13): past it the process is killed
// in the background (the runner may take its grace to reap it) and the caller returns at once; the stalled write then fails on the
// closed pipe and frees the writer.
func (s *server) write(raw []byte) error {
	timer := time.NewTimer(s.writeTimeout)
	defer timer.Stop()
	select {
	case s.wsem <- struct{}{}:
	case <-timer.C:
		s.stall()
		return errWriteStalled
	case <-s.stalled:
		return errWriteStalled
	}
	select {
	case <-s.stalled:
		// The server stalled while this write waited for the writer: nothing more goes to its input (review F1B-13).
		<-s.wsem
		return errWriteStalled
	default:
	}
	done := make(chan error, 1)
	go func() {
		defer func() { <-s.wsem }()
		done <- s.sess.Write(string(raw))
	}()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		s.stall()
		return errWriteStalled
	case <-s.stalled:
		return errWriteStalled
	}
}

// writeProtected acquires the writer before asking for the one-shot lease. No background writer may outlive it.
func (s *server) writeProtected(ctx context.Context, admit func(string, int, func(time.Time) (int, error)) error, operation, line string) error {
	timer := time.NewTimer(s.writeTimeout)
	defer timer.Stop()
	select {
	case s.wsem <- struct{}{}:
		defer func() { <-s.wsem }()
	case <-timer.C:
		return errWriteStalled
	case <-ctx.Done():
		return ctx.Err()
	case <-s.stalled:
		return errWriteStalled
	}
	select {
	case <-s.stalled:
		return errWriteStalled
	default:
	}
	writer, ok := s.sess.(ports.SessionDeadlineWriter)
	if !ok || !writer.SupportsWriteDeadline() {
		return errors.New("codex stdin does not support write deadlines")
	}
	return admit(operation, len(line)+1, func(deadline time.Time) (int, error) {
		n, err := writer.WriteLineUntil(line, deadline)
		if n > 0 && n < len(line)+1 {
			// A partial JSON line must never be continued by another request.
			s.stall()
		}
		return n, err
	})
}

// stall fences a server that stopped reading its input (review F1B-13): at once no call is registered any more and every pending
// call fails with ErrServerExited, so no late reply of the killed process counts as success; the process is killed and reaped in
// the background, and wait closes the rest when it exits.
func (s *server) stall() {
	s.pmu.Lock()
	// Published under the lock that resolves responses (review round 4): a response is either delivered before the stall or never.
	s.stallOnce.Do(func() { close(s.stalled) })
	s.exited = true
	pending := s.pending
	s.pending = make(map[int64]chan callResult)
	s.pmu.Unlock()
	for _, ch := range pending {
		ch <- callResult{err: ports.ErrServerExited}
	}
	go s.stopSession()
}

// specParams maps a thread spec to the params it shares with thread/start and thread/resume.
func specParams(spec ports.ThreadSpec) threadSpecParams {
	if spec.Hands {
		spec.Sandbox, spec.ApprovalPolicy = "read-only", nativeApprovalPolicy
	}
	return threadSpecParams{
		Cwd:              spec.Cwd,
		BaseInstructions: spec.BaseInstructions,
		Model:            spec.Model,
		Sandbox:          spec.Sandbox,
		ApprovalPolicy:   spec.ApprovalPolicy,
		Config:           threadConfig(spec),
	}
}

// threadConfig returns the server configuration of a thread: the config of the spec, plus the effort as the CLI's reasoning
// effort when the spec names one and the config does not set it. The caller's map is never changed.
func threadConfig(spec ports.ThreadSpec) map[string]any {
	if spec.Effort == "" && !spec.GenerateImages {
		return spec.Config
	}
	cfg := make(map[string]any, len(spec.Config)+1)
	maps.Copy(cfg, spec.Config)
	if _, ok := cfg[reasoningEffortKey]; !ok && spec.Effort != "" {
		cfg[reasoningEffortKey] = spec.Effort
	}
	if spec.GenerateImages {
		cfg["features.image_generation"] = true
		cfg["features.image_generation_animation"] = false
		cfg["features.code_mode"] = map[string]any{
			"enabled": false, "direct_only_tool_namespaces": []string{"image_gen"},
		}
	}
	return cfg
}

// dynamicSpecs maps the dynamic tools of a thread to the function tools of thread/start; a tool without an input schema
// declares an object.
func dynamicSpecs(tools []ports.DynamicTool) []dynamicToolSpec {
	if len(tools) == 0 {
		return nil
	}
	out := make([]dynamicToolSpec, 0, len(tools))
	for _, t := range tools {
		schema := t.InputSchema
		if len(schema) == 0 {
			schema = json.RawMessage("{\"type\":\"object\"}")
		}
		out = append(out, dynamicToolSpec{Type: "function", Name: t.Name, Description: t.Description, InputSchema: schema})
	}
	return out
}

// inputItems maps a turn input to the input items of the server: its text when not empty, then its local images.
func inputItems(in ports.TurnInput) []userInput {
	items := make([]userInput, 0, 1+len(in.Images))
	if in.Text != "" {
		items = append(items, userInput{Type: "text", Text: in.Text})
	}
	for _, p := range in.Images {
		items = append(items, userInput{Type: "localImage", Path: p})
	}
	if in.Audio != "" {
		items = append(items, userInput{Type: "localAudio", Path: in.Audio})
	}
	return items
}

// requireIDs reports an empty id, which no request may carry.
func requireIDs(ids ...string) error {
	if slices.Contains(ids, "") {
		return errors.New("codex app-server: empty id")
	}
	return nil
}
