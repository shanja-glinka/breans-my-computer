package claudesession

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

var (
	_ ports.Session       = (*fakeSession)(nil)
	_ ports.SessionRunner = (*fakeRunner)(nil)
)

// fakeListener keeps HTTP setup and shutdown testable without opening a socket. MCP requests go directly to the handler.
type fakeListener struct {
	done chan struct{}
	once sync.Once
}

// Accept waits for Close since test requests are given directly to the handler.
func (l *fakeListener) Accept() (net.Conn, error) {
	<-l.done
	return nil, net.ErrClosed
}

// Close ends the simulated listener.
func (l *fakeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

// Addr returns the loopback address used in the test MCP config.
func (*fakeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 43210} }

// fakeRunner starts in-memory processes. onStart runs once for every started process, so a test can script what it prints first;
// the runner answers control requests itself, unless interruptFails is set.
type fakeRunner struct {
	mu             sync.Mutex
	onStart        func(f *fakeSession, p ports.Process)
	beforeWrite    func(f *fakeSession, line string)
	interruptFails bool
	// silent leaves control requests unanswered, as a process that is still loading does.
	silent   bool
	starts   []ports.Process
	sessions []*fakeSession
}

// Start implements ports.SessionRunner.
func (r *fakeRunner) Start(_ context.Context, p ports.Process) (ports.Session, error) {
	f := &fakeSession{runner: r, out: make(chan string, 4096), done: make(chan struct{}), reaped: make(chan struct{})}
	r.mu.Lock()
	r.starts = append(r.starts, p)
	r.sessions = append(r.sessions, f)
	onStart := r.onStart
	r.mu.Unlock()
	if onStart != nil {
		onStart(f, p)
	}
	return f, nil
}

// count returns how many processes were started.
func (r *fakeRunner) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.starts)
}

// process returns the i-th started process.
func (r *fakeRunner) process(t *testing.T, i int) ports.Process {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if i >= len(r.starts) {
		t.Fatalf("process %d not started (have %d)", i, len(r.starts))
	}
	return r.starts[i]
}

// session returns the i-th started process as a fake.
func (r *fakeRunner) session(t *testing.T, i int) *fakeSession {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if i >= len(r.sessions) {
		t.Fatalf("session %d not started (have %d)", i, len(r.sessions))
	}
	return r.sessions[i]
}

// setInterruptFails makes the next control requests answer with an error.
func (r *fakeRunner) setInterruptFails(fail bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.interruptFails = fail
}

// handle answers a control request of the host the way the process would.
func (r *fakeRunner) handle(f *fakeSession, line string) {
	var req struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
	}
	if json.Unmarshal([]byte(line), &req) != nil || req.Type != "control_request" {
		return
	}
	r.mu.Lock()
	fail, silent := r.interruptFails, r.silent
	r.mu.Unlock()
	if silent {
		return
	}
	if fail {
		f.emit(lineOf(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": req.RequestID, "error": "refused"}}))
		return
	}
	f.send(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": req.RequestID}})
}

// fakeSession is an in-memory process: out is its stdout, the lines written to it are recorded, and exit ends it.
type fakeSession struct {
	runner *fakeRunner
	out    chan string
	done   chan struct{}
	reaped chan struct{}

	mu     sync.Mutex
	exited bool
	writes []string
	kills  int
}

// Lines implements ports.Session.
func (f *fakeSession) Lines() <-chan string { return f.out }

// Write implements ports.Session: it records the line and lets the runner answer it.
func (f *fakeSession) Write(line string) error {
	if f.runner.beforeWrite != nil {
		f.runner.beforeWrite(f, line)
	}
	f.mu.Lock()
	if f.exited {
		f.mu.Unlock()
		return errors.New("fake stdin closed")
	}
	f.writes = append(f.writes, line)
	f.mu.Unlock()
	f.runner.handle(f, line)
	return nil
}

// Wait implements ports.Session: it returns once the process exited.
func (f *fakeSession) Wait() error {
	<-f.done
	close(f.reaped)
	return nil
}

// Kill implements ports.Session.
func (f *fakeSession) Kill() {
	f.mu.Lock()
	f.kills++
	f.mu.Unlock()
	f.exit()
}

// exit ends the process: its stdout closes, and Wait returns.
func (f *fakeSession) exit() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.exited {
		return
	}
	f.exited = true
	close(f.out)
	close(f.done)
}

// die simulates the process ending by itself.
func (f *fakeSession) die() { f.exit() }

// send prints one stdout line of the process.
func (f *fakeSession) send(v any) { f.emit(lineOf(v)) }

// emit prints one raw stdout line of the process; lines after the exit are dropped.
func (f *fakeSession) emit(line string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.exited {
		return
	}
	f.out <- line
}

// written returns the lines written to the process so far.
func (f *fakeSession) written() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.writes...)
}

// inputs returns the user messages written to the process so far.
func (f *fakeSession) inputs() []string {
	return slices.DeleteFunc(f.written(), func(line string) bool { return !strings.Contains(line, `"type":"user"`) })
}

// killCount returns how many times the process was killed.
func (f *fakeSession) killCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kills
}

// lineOf encodes one stdout line of the process.
func lineOf(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// lifecycle is a command_lifecycle line of the process.
func lifecycle(uuid, state string) map[string]any {
	return map[string]any{"type": "command_lifecycle", "command_uuid": uuid, "state": state}
}

// assistantText is an assistant line with one text block.
func assistantText(text string) map[string]any {
	return map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}}
}

// assistantTool is an assistant line with one tool use block.
func assistantTool(id, name string) map[string]any {
	return map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "id": id, "name": name, "input": map[string]any{}}}}}
}

// toolResultLine is a user line that carries one tool result.
func toolResultLine(id string, isError bool) map[string]any {
	return map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "is_error": isError}}}}
}

// resultLine is the result line that ends a turn, with its usage.
func resultLine(subtype string, isError bool, input, cacheRead, cacheCreate, output int64) map[string]any {
	return map[string]any{"type": "result", "subtype": subtype, "is_error": isError, "usage": map[string]any{
		"input_tokens": input, "cache_read_input_tokens": cacheRead, "cache_creation_input_tokens": cacheCreate, "output_tokens": output,
	}}
}

// nextEvent returns the next event of the server, or fails the test after three seconds.
func nextEvent(t *testing.T, ch <-chan ports.AgentEvent) ports.AgentEvent {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("events closed early")
		}
		return ev
	case <-time.After(3 * time.Second):
		t.Fatal("no event within 3s")
	}
	return ports.AgentEvent{}
}

// untilCompleted returns the events up to and including the next turn completion.
func untilCompleted(t *testing.T, ch <-chan ports.AgentEvent) []ports.AgentEvent {
	t.Helper()
	var out []ports.AgentEvent
	for {
		ev := nextEvent(t, ch)
		out = append(out, ev)
		if ev.Kind == ports.AgentTurnCompleted {
			return out
		}
	}
}

// kindsOf lists the kinds of events in order.
func kindsOf(evs []ports.AgentEvent) []ports.AgentEventKind {
	out := make([]ports.AgentEventKind, 0, len(evs))
	for _, ev := range evs {
		out = append(out, ev.Kind)
	}
	return out
}
