package claudesession

import (
	"context"
	"net/http"
	"sync"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// pendingInput is one user input written to a process whose start the process has not reported yet. The turn of the input holds
// open until every pending input has started.
type pendingInput struct {
	uuid   string
	turnID string
}

type pendingControl struct {
	turnID string
	reply  chan error
}

// toolUse binds an ID to the first turn and tool that Claude announced for it.
type toolUse struct {
	turn   uint64
	name   string
	result bool
}

// thread is one Claude Code session of the server: its process (at most one at a time), its turn and inputs, and the MCP handler
// of its dynamic tools. The fields after mu are guarded by mu.
type thread struct {
	id         string
	configPath string

	// spawning serializes thread setup, resume, and failed setup cleanup.
	spawning chan struct{}
	// sendMu serializes turn reservation and stdin admission across all kinds of writes.
	sendMu sync.Mutex

	mu            sync.Mutex
	spec          ports.ThreadSpec
	cwd           string
	handler       http.Handler
	bearer        string
	protected     bool
	proc          *process
	resumeMissing bool
	activeTurn    string
	turnSerial    uint64
	turnStarted   bool
	interrupted   bool
	pending       []pendingInput
	written       map[string]struct{}
	toolUses      map[string]toolUse
	toolChanged   chan struct{}
	controls      map[string]pendingControl
	usage         ports.AgentUsage
}

// newThread returns a thread with no process yet.
func newThread(id, configPath string) *thread {
	return &thread{
		id:          id,
		configPath:  configPath,
		spawning:    make(chan struct{}, 1),
		written:     make(map[string]struct{}),
		toolUses:    make(map[string]toolUse),
		toolChanged: make(chan struct{}),
		controls:    make(map[string]pendingControl),
	}
}

func (t *thread) lockSpawn(ctx, stop context.Context) error {
	select {
	case t.spawning <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-stop.Done():
		return ports.ErrServerExited
	}
}

func (t *thread) unlockSpawn() { <-t.spawning }

// activeTurnID returns the running turn, or "" when none runs.
func (t *thread) activeTurnID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.activeTurn
}

// snapshotSpec returns the spec the thread runs with.
func (t *thread) snapshotSpec() ports.ThreadSpec {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.spec
}

// journalCwd returns the working directory of the thread's process, which names its journal directory.
func (t *thread) journalCwd() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cwd
}

// clearTurn ends the bookkeeping of the running turn; the caller holds mu.
func (t *thread) clearTurn() {
	t.activeTurn = ""
	t.turnStarted = false
	t.interrupted = false
	t.signalToolChange()
}

// signalToolChange wakes correlations waiting for stdout or for the end of their turn. The caller holds mu.
func (t *thread) signalToolChange() {
	close(t.toolChanged)
	t.toolChanged = make(chan struct{})
}

// forgetControl drops a control request whose wait ended.
func (t *thread) forgetControl(reqID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.controls, reqID)
}

// canSteer checks both the bound turn and the process that can receive the input. The caller holds mu.
func (t *thread) canSteer(turnID string) bool {
	return t.activeTurn == turnID && t.proc != nil && !t.proc.closing && t.proc.resumeErr == nil
}

// kill ends the process of the thread, if it runs; its exit is reported by the waiter.
func (t *thread) kill() {
	t.mu.Lock()
	proc := t.proc
	if proc != nil {
		proc.closing = true
	}
	t.mu.Unlock()
	if proc != nil {
		proc.kill()
	}
}
