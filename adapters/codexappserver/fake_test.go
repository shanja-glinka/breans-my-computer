package codexappserver

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

var (
	_ ports.Session          = (*fakeSession)(nil)
	_ ports.SessionFinalizer = (*fakeSession)(nil)
	_ ports.SessionRunner    = (*fakeRunner)(nil)
)

// j turns a JSON test line written with single quotes into the double-quoted form the protocol needs.
func j(s string) string {
	return strings.ReplaceAll(s, "'", "\"")
}

// wireLine is one line the client wrote, or one the fake server sends: a request or notification when Method is set, a
// response otherwise.
type wireLine struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// fakeRunner is a ports.SessionRunner whose processes are in-memory servers. handle scripts a server: it is called for every
// request and notification the client writes, and answers through the fakeSession it is given.
type fakeRunner struct {
	handle   func(f *fakeSession, req wireLine)
	startErr error

	mu       sync.Mutex
	starts   []ports.Process
	sessions []*fakeSession
}

// Start implements ports.SessionRunner. As the process runner does, a start context that ends kills the process.
func (r *fakeRunner) Start(ctx context.Context, p ports.Process) (ports.Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.startErr != nil {
		return nil, r.startErr
	}
	f := &fakeSession{runner: r, out: make(chan string, 4096), done: make(chan struct{})}
	r.starts = append(r.starts, p)
	r.sessions = append(r.sessions, f)
	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				f.exit()
			case <-f.done:
			}
		}()
	}
	return f, nil
}

// only returns the one session the runner started.
func (r *fakeRunner) only(t *testing.T) *fakeSession {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sessions) != 1 {
		t.Fatalf("sessions started = %d, want 1", len(r.sessions))
	}
	return r.sessions[0]
}

// process returns the process the runner was asked to start first.
func (r *fakeRunner) process(t *testing.T) ports.Process {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.starts) == 0 {
		t.Fatal("no process started")
	}
	return r.starts[0]
}

// fakeSession is the in-memory process: out is its stdout, the lines it is written are recorded, and exit ends it.
type fakeSession struct {
	runner *fakeRunner
	out    chan string
	done   chan struct{}

	mu          sync.Mutex
	closed      bool
	writes      []string
	kills       int
	finalized   int
	finalizeErr error
}

// Lines implements ports.Session.
func (f *fakeSession) Lines() <-chan string { return f.out }

// Write implements ports.Session. It records the line and lets the scripted server answer a request or a notification.
func (f *fakeSession) Write(line string) error {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return errors.New("fake stdin closed")
	}
	f.writes = append(f.writes, line)
	f.mu.Unlock()
	var req wireLine
	if json.Unmarshal([]byte(line), &req) != nil || req.Method == "" || f.runner.handle == nil {
		return nil
	}
	f.runner.handle(f, req)
	return nil
}

// Wait implements ports.Session: it returns once the process exited.
func (f *fakeSession) Wait() error {
	<-f.done
	return nil
}

// Kill implements ports.Session.
func (f *fakeSession) Kill() {
	f.mu.Lock()
	f.kills++
	f.mu.Unlock()
	f.exit()
}

// Finalize implements ports.SessionFinalizer.
func (f *fakeSession) Finalize() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finalized++
	return f.finalizeErr
}

// exit ends the process: its stdout closes and Wait returns. Only the first call has an effect.
func (f *fakeSession) exit() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	f.closed = true
	close(f.out)
	close(f.done)
}

// emit writes one line to the client's stdout; after the exit the line is dropped.
func (f *fakeSession) emit(line string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	f.out <- line
}

// send emits a JSON value as one line.
func (f *fakeSession) send(v any) {
	raw, _ := json.Marshal(v) // the test shapes always encode
	f.emit(string(raw))
}

// respond answers the request with id.
func (f *fakeSession) respond(id json.RawMessage, result any) {
	f.send(map[string]any{"id": id, "result": result})
}

// fail answers the request with id with a JSON-RPC error.
func (f *fakeSession) fail(id json.RawMessage, code int, message string) {
	f.send(map[string]any{"id": id, "error": map[string]any{"code": code, "message": message}})
}

// notify emits a notification.
func (f *fakeSession) notify(method string, params any) {
	f.send(map[string]any{"method": method, "params": params})
}

// lines returns the decoded lines the client wrote so far, in order.
func (f *fakeSession) lines() []wireLine {
	f.mu.Lock()
	raw := append([]string(nil), f.writes...)
	f.mu.Unlock()
	out := make([]wireLine, 0, len(raw))
	for _, line := range raw {
		var l wireLine
		if json.Unmarshal([]byte(line), &l) == nil {
			out = append(out, l)
		}
	}
	return out
}

// hasWrite reports whether the client wrote a request or a notification of method.
func (f *fakeSession) hasWrite(method string) bool {
	for _, l := range f.lines() {
		if l.Method == method {
			return true
		}
	}
	return false
}

// lastParams returns the params of the last request of method the client wrote.
func (f *fakeSession) lastParams(t *testing.T, method string) map[string]any {
	t.Helper()
	lines := f.lines()
	for _, line := range slices.Backward(lines) {
		if line.Method == method {
			var m map[string]any
			if err := json.Unmarshal(line.Params, &m); err != nil {
				t.Fatalf("%s params: %v", method, err)
			}
			return m
		}
	}
	t.Fatalf("no %s request written", method)
	return nil
}

// killCount returns how many times the client killed the process.
func (f *fakeSession) killCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kills
}

// finalizeCount returns how many times the client finalized the process.
func (f *fakeSession) finalizeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.finalized
}

// handshakeThen answers initialize, ignores the initialized notification and hands every other request to next.
func handshakeThen(next func(f *fakeSession, req wireLine)) func(f *fakeSession, req wireLine) {
	return func(f *fakeSession, req wireLine) {
		switch req.Method {
		case "initialize":
			f.respond(req.ID, map[string]any{"userAgent": "fake/0.0"})
		case "initialized":
		default:
			if next != nil {
				next(f, req)
			}
		}
	}
}

// paramOf returns a string param of a request, or "" when it is absent.
func paramOf(req wireLine, key string) string {
	var m map[string]any
	if json.Unmarshal(req.Params, &m) != nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}
