package codexappserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/selfcheck"
)

const (
	nativeCommandApproval = "item/commandExecution/requestApproval"
	nativePatchApproval   = "item/fileChange/requestApproval"
	nativeImageTool       = "view_image"
	nativeApprovalPolicy  = "untrusted"
	nativeImageLimit      = 10 * 1024 * 1024
	nativeStdinEvidence   = "stdin"
)

type trackedRunner interface {
	StartTracked(context.Context, ports.Process, []*os.File) (ports.Session, error)
}

type sessionTree interface {
	EndTree(context.Context, time.Duration) error
}

type nativeApproval struct {
	ThreadID   string          `json:"threadId"`
	TurnID     string          `json:"turnId"`
	ItemID     string          `json:"itemId"`
	Kind       string          `json:"kind"`
	ApprovalID string          `json:"approvalId"`
	GrantRoot  string          `json:"grantRoot"`
	Command    string          `json:"command"`
	Network    json.RawMessage `json:"networkApprovalContext"`
}

type nativeThread struct {
	root     string
	rootTurn string
	cwd      string
	turn     string
}

type nativeItem struct {
	thread, turn, item, class string
}

type nativeState struct {
	decide func(context.Context, ports.NativeCall) ports.NativeVerdict
	tree   sessionTree
	grace  time.Duration

	mu       sync.Mutex
	ending   bool
	threads  map[string]nativeThread
	accepted map[nativeItem]bool
	stdin    map[nativeItem]bool
	steered  map[string]map[string]bool

	steerMu sync.Mutex
}

// validateNativeSpec keeps ordinary threads and unreviewed configuration out of the dedicated process.
func (s *server) validateNativeSpec(spec ports.ThreadSpec) error {
	if spec.Hands != (s.native != nil) || spec.Hands && (spec.GenerateImages || !filepath.IsAbs(spec.Cwd)) {
		return errors.New("codex app-server thread does not match the hands process profile")
	}
	if spec.Hands {
		for key := range spec.Config {
			switch key {
			case "web_search", "model_auto_compact_token_limit", reasoningEffortKey:
			default:
				return errors.New("codex app-server hands rejects tool configuration overrides")
			}
		}
	}
	return nil
}

// canStart reports whether a loaded owner-facing thread may start a hands turn.
func (n *nativeState) canStart(threadID string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return !n.ending && n.threads[threadID].root == threadID
}

// stopSession shuts down the tracked tree or the ordinary interactive process.
func (s *server) stopSession() {
	if s.native != nil {
		_ = s.stopNativeTree()
		return
	}
	s.sess.Kill()
}

// EndTree closes native admission and proves the tracked process tree has stopped.
func (s *server) EndTree(ctx context.Context, grace time.Duration) error {
	if s.native == nil {
		return errors.New("codex app-server has no tracked process tree")
	}
	s.native.mu.Lock()
	s.native.ending = true
	s.native.mu.Unlock()
	s.toolCancel()
	return s.native.tree.EndTree(ctx, grace)
}

// stopNativeTree bounds a shutdown attempt so the caller can retry an unproved stop.
func (s *server) stopNativeTree() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.EndTree(ctx, s.native.grace)
}

// checkNativeExtensions requires a complete empty inventory before a hands server can run a turn.
func (s *server) checkNativeExtensions(ctx context.Context, threadID string) error {
	params := map[string]string{}
	if threadID != "" {
		params["threadId"] = threadID
	}
	for _, method := range []string{"hooks/list", "mcpServerStatus/list"} {
		var result struct {
			Data       []json.RawMessage `json:"data"`
			NextCursor *string           `json:"nextCursor"`
		}
		if err := s.call(ctx, method, params, &result); err != nil {
			return err
		}
		if result.Data == nil || result.NextCursor != nil {
			return selfcheck.Finding(fmt.Errorf("codex app-server hands requires a complete %s answer", method))
		}
		for _, raw := range result.Data {
			// hooks/list answers with one entry per working directory, also when it has no hooks; a server of its own is an entry of the other list.
			var entry struct {
				Hooks  *[]json.RawMessage `json:"hooks"`
				Errors []json.RawMessage  `json:"errors"`
			}
			if method != "hooks/list" || json.Unmarshal(raw, &entry) != nil || entry.Hooks == nil || len(*entry.Hooks) != 0 || len(entry.Errors) != 0 {
				return selfcheck.Finding(fmt.Errorf("codex app-server hands requires an empty %s inventory", method))
			}
		}
	}
	return nil
}

// nativeSpecs adds only the host-gated image reader to the thread's declared tools.
func nativeSpecs(tools []ports.DynamicTool) []dynamicToolSpec {
	specs := dynamicSpecs(tools)
	for _, tool := range specs {
		if tool.Name == nativeImageTool {
			return specs
		}
	}
	return append(specs, dynamicToolSpec{
		Type: "function", Name: nativeImageTool, Description: "Read a local PNG, JPEG, WebP or GIF image.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`),
	})
}

// registerNativeThread checks the loaded thread's inventories before arming its approvals.
func (s *server) registerNativeThread(ctx context.Context, threadID, cwd string) error {
	if err := s.checkNativeExtensions(ctx, threadID); err != nil {
		return err
	}
	n := s.native
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ending {
		return ports.ErrServerExited
	}
	n.threads[threadID] = nativeThread{root: threadID, cwd: cwd}
	return nil
}

// nativeNotification maintains approval identities and reports completions that had no matching accept.
func (s *server) nativeNotification(msg rpcMessage) (suppress bool) {
	n := s.native
	if n == nil {
		return false
	}
	switch msg.Method {
	case "thread/started":
		var notice struct {
			Thread struct {
				ID             string `json:"id"`
				ParentThreadID string `json:"parentThreadId"`
			} `json:"thread"`
		}
		if json.Unmarshal(msg.Params, &notice) == nil {
			n.linkThread(notice.Thread.ID, notice.Thread.ParentThreadID)
		}
	case "turn/started", "turn/completed":
		var notice turnNotice
		if json.Unmarshal(msg.Params, &notice) == nil {
			return n.noteTurn(msg.Method, notice)
		}
	case "item/completed", "item/started":
		var notice itemNotice
		if json.Unmarshal(msg.Params, &notice) == nil {
			return s.noteNativeItem(msg.Method, notice)
		}
	default:
		var notice struct {
			ThreadID string `json:"threadId"`
		}
		if json.Unmarshal(msg.Params, &notice) == nil && notice.ThreadID != "" {
			return !n.isRoot(notice.ThreadID)
		}
	}
	return false
}

// linkThread resolves each reported child to its root, including nested children.
func (n *nativeState) linkThread(id, parentID string) {
	if id == "" || parentID == "" || id == parentID {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	parent, known := n.threads[parentID]
	rootTurn := n.threads[parent.root].turn
	if _, exists := n.threads[id]; known && !exists && rootTurn != "" &&
		(parent.root == parentID || parent.rootTurn == rootTurn) {
		n.threads[id] = nativeThread{root: parent.root, rootTurn: rootTurn, cwd: parent.cwd}
	}
}

// noteTurn closes new approvals at turn completion while preserving evidence for commands still running.
func (n *nativeState) noteTurn(method string, notice turnNotice) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	thread, known := n.threads[notice.ThreadID]
	if !known {
		return true
	}
	if method == "turn/started" && !n.ending {
		thread.turn = notice.Turn.ID
	} else if thread.turn == notice.Turn.ID {
		thread.turn = ""
		delete(n.steered, notice.ThreadID)
		for item := range n.stdin {
			if item.thread == notice.ThreadID && item.turn == notice.Turn.ID {
				delete(n.stdin, item)
			}
		}
	}
	n.threads[notice.ThreadID] = thread
	return thread.root != notice.ThreadID
}

// isRoot reports whether the thread is registered as the owner-facing conversation.
func (n *nativeState) isRoot(threadID string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	thread, ok := n.threads[threadID]
	return ok && thread.root == threadID
}

// noteNativeItem consumes approval evidence and keeps child activity out of the conversation event stream.
func (s *server) noteNativeItem(method string, notice itemNotice) bool {
	n := s.native
	n.mu.Lock()
	defer n.mu.Unlock()
	thread, known := n.threads[notice.ThreadID]
	class := nativeItemClass(notice.Item.Type)
	if method == "item/completed" && class != "" {
		if class == "command" && notice.Item.Source == "unifiedExecInteraction" {
			class = nativeStdinEvidence
		}
		key := nativeItem{notice.ThreadID, notice.TurnID, notice.Item.ID, class}
		allowed := n.accepted[key]
		delete(n.accepted, key)
		if class == "command" {
			key.class = nativeStdinEvidence
			delete(n.accepted, key)
		}
		if class == "forbidden" || !allowed && notice.Item.Status != "declined" {
			s.queue.push(n.unasked(notice, thread))
			if !n.ending {
				n.ending = true
				go s.stopSession()
			}
		}
		return true
	}
	return !known || thread.root != notice.ThreadID || class != ""
}

// unasked attributes a native protocol violation to the owner-facing conversation.
func (n *nativeState) unasked(notice itemNotice, thread nativeThread) ports.AgentEvent {
	rootID := thread.root
	if rootID == "" {
		for id, candidate := range n.threads {
			if candidate.root == id && candidate.turn != "" {
				if rootID != "" {
					rootID = ""
					break
				}
				rootID = id
			}
		}
	}
	ev := ports.AgentEvent{Kind: ports.AgentNativeUnasked, ThreadID: notice.ThreadID, TurnID: notice.TurnID, Tool: notice.Item.Type, At: time.Now()}
	if rootID != "" {
		ev.ThreadID = rootID
		if turn := n.threads[rootID].turn; turn != "" {
			ev.TurnID = turn
		}
	}
	return ev
}

// nativeItemClass identifies protocol items that can access the computer.
func nativeItemClass(itemType string) string {
	switch itemType {
	case "commandExecution":
		return "command"
	case "fileChange":
		return "files"
	case "imageView", "mcpToolCall", "imageGeneration":
		return "forbidden"
	default:
		return ""
	}
}

// queueNativeApproval delegates only known, current one-shot command and file approvals.
func (s *server) queueNativeApproval(msg rpcMessage) bool {
	n := s.native
	if n == nil {
		return false
	}
	var p nativeApproval
	if json.Unmarshal(msg.Params, &p) != nil || p.ItemID == "" || p.GrantRoot != "" ||
		len(p.Network) != 0 && string(p.Network) != "null" {
		return false
	}
	var class, tool string
	callID := p.ItemID
	switch msg.Method {
	case nativeCommandApproval:
		class = "command"
		switch p.Kind {
		case "", "command":
			if p.ApprovalID != "" || strings.TrimSpace(p.Command) == "" {
				return false
			}
			tool = "exec_command"
		case "writeStdin":
			if p.ApprovalID == "" {
				return false
			}
			tool, callID = "write_stdin", "write_stdin:"+p.ApprovalID
		default:
			return false
		}
	case nativePatchApproval:
		if p.Kind != "" || p.ApprovalID != "" {
			return false
		}
		class, tool = "files", "apply_patch"
	default:
		return false
	}
	n.mu.Lock()
	thread, live := n.liveThreadLocked(p.ThreadID, p.TurnID)
	if live && tool == "write_stdin" {
		callback := nativeItem{p.ThreadID, p.TurnID, callID, tool}
		live = !n.stdin[callback]
		if live {
			if n.stdin == nil {
				n.stdin = make(map[nativeItem]bool)
			}
			n.stdin[callback] = true
		}
	}
	n.mu.Unlock()
	if !live {
		return false
	}
	call := ports.NativeCall{ThreadID: p.ThreadID, TurnID: p.TurnID, CallID: callID, Tool: tool, Class: class}
	if p.ThreadID != thread.root {
		call.ParentThreadID = thread.root
	}
	s.tools.Add(1)
	go s.serveNativeApproval(msg.ID, p.ItemID, call)
	return true
}

// liveThread reads the current turn identity without holding the approval callback under the state mutex.
func (n *nativeState) liveThread(threadID, turnID string) (nativeThread, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.liveThreadLocked(threadID, turnID)
}

func (n *nativeState) liveThreadLocked(threadID, turnID string) (nativeThread, bool) {
	thread := n.threads[threadID]
	rootTurn := n.threads[thread.root].turn
	return thread, !n.ending && turnID != "" && thread.turn == turnID && rootTurn != "" &&
		(thread.root == threadID || thread.rootTurn == rootTurn)
}

// serveNativeApproval sends a one-shot decision and records only the matching item.
func (s *server) serveNativeApproval(id json.RawMessage, itemID string, call ports.NativeCall) {
	defer s.tools.Done()
	verdict := s.decideNative(call)
	class := call.Class
	if call.Tool == "write_stdin" {
		class = nativeStdinEvidence
	}
	key := nativeItem{call.ThreadID, call.TurnID, itemID, class}
	decision := "decline"
	n := s.native
	recorded := false
	if verdict.Allow {
		n.mu.Lock()
		_, live := n.liveThreadLocked(call.ThreadID, call.TurnID)
		if live && (!n.accepted[key] || call.Tool == "write_stdin") {
			recorded = !n.accepted[key]
			n.accepted[key] = true
			decision = "accept"
		}
		n.mu.Unlock()
	} else {
		s.steerNativeDenial(call, verdict)
	}
	raw, _ := json.Marshal(rpcReply{ID: id, Result: map[string]string{"decision": decision}})
	if err := s.write(raw); err != nil && decision == "accept" {
		n.mu.Lock()
		if recorded {
			delete(n.accepted, key)
		}
		n.mu.Unlock()
	}
}

// decideNative converts a missing callback, stale turn or callback panic into a decline.
func (s *server) decideNative(call ports.NativeCall) (verdict ports.NativeVerdict) {
	defer func() {
		if recover() != nil {
			verdict = ports.NativeVerdict{}
		}
	}()
	n := s.native
	if _, ok := n.liveThread(call.ThreadID, call.TurnID); !ok || n.decide == nil || s.toolCtx.Err() != nil {
		return ports.NativeVerdict{}
	}
	return n.decide(s.toolCtx, call)
}

// steerNativeDenial sends the reason at most once per turn before answering a refusal.
func (s *server) steerNativeDenial(call ports.NativeCall, verdict ports.NativeVerdict) {
	if strings.TrimSpace(verdict.Text) == "" {
		return
	}
	n := s.native
	n.steerMu.Lock()
	defer n.steerMu.Unlock()
	n.mu.Lock()
	_, live := n.liveThreadLocked(call.ThreadID, call.TurnID)
	key := verdict.Code
	if key == "" {
		key = verdict.Text
	}
	reasons := n.steered[call.ThreadID]
	if !live || reasons[key] {
		n.mu.Unlock()
		return
	}
	if reasons == nil {
		reasons = make(map[string]bool)
		n.steered[call.ThreadID] = reasons
	}
	reasons[key] = true
	n.mu.Unlock()
	ctx, cancel := context.WithTimeout(s.toolCtx, 2*time.Second)
	defer cancel()
	_, _ = s.SteerTurn(ctx, call.ThreadID, call.TurnID, ports.TurnInput{Text: "[Breans] " + verdict.Text})
}

// runNativeImage opens a local image only after the current turn's native approval.
func (s *server) runNativeImage(p toolCallParams, thread nativeThread) ports.ToolResult {
	var args struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(p.Arguments, &args) != nil || args.Path == "" || p.CallID == "" {
		return ports.ToolResult{Text: "Invalid image path."}
	}
	call := ports.NativeCall{ThreadID: p.ThreadID, TurnID: p.TurnID, CallID: p.CallID, Tool: nativeImageTool, Class: "files"}
	if verdict := s.decideNative(call); !verdict.Allow {
		if verdict.Text == "" {
			verdict.Text = toolUnavailable
		}
		return ports.ToolResult{Text: verdict.Text}
	}
	if _, ok := s.native.liveThread(p.ThreadID, p.TurnID); !ok {
		return ports.ToolResult{Text: toolUnavailable}
	}
	path := args.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(thread.cwd, path)
	}
	return readNativeImage(path)
}

// readNativeImage accepts only bounded regular files with a supported image format.
func readNativeImage(path string) ports.ToolResult {
	refused := ports.ToolResult{Text: "The image must be a regular PNG, JPEG, WebP or GIF file of at most 10 MiB."}
	// A path may be replaced by a FIFO between validation and open.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: the live turn has native file approval. Only a bounded regular image from this read-only descriptor is returned.
	if err != nil {
		return refused
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > nativeImageLimit {
		return refused
	}
	data, err := io.ReadAll(io.LimitReader(f, nativeImageLimit+1))
	if err != nil || len(data) > nativeImageLimit || nativeImageMIME(data) == "" {
		return refused
	}
	return ports.ToolResult{Success: true, Image: data}
}

// nativeImageMIME limits model-facing image data to the supported formats.
func nativeImageMIME(data []byte) string {
	switch mime := http.DetectContentType(data); mime {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return mime
	default:
		return ""
	}
}
