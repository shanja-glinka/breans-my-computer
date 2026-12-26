package claudesession

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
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
	// greeting marks the request that asks a resumed process whether it is up; its answer interrupts nothing.
	greeting bool
}

// toolUse binds an ID to the first turn and tool that Claude announced for it.
type toolUse struct {
	turn   uint64
	name   string
	result bool
	parent string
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

	mu              sync.Mutex
	spec            ports.ThreadSpec
	cwd             string
	handler         http.Handler
	bearer          string
	protected       bool
	proc            *process
	resumeMissing   bool
	activeTurn      string
	turnSerial      uint64
	turnStarted     bool
	interrupted     bool
	refusal         ports.ErrorKind // why the provider refuses the active turn (noteRefusal)
	limitUntil      time.Time
	failedInput     string // how an earlier input of the active turn failed; "" when none did
	pending         []pendingInput
	written         map[string]struct{}
	toolUses        map[string]toolUse
	nativeApprovals map[string]nativeApproval
	activeAgents    int
	searched        bool // the model has used the web search or the fetch of the CLI
	searchedTurn    string
	toolChanged     chan struct{}
	controls        map[string]pendingControl
	usage           ports.AgentUsage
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
	clear(t.nativeApprovals)
	t.activeAgents = 0
	t.turnStarted = false
	t.interrupted = false
	t.refusal, t.limitUntil, t.failedInput = "", time.Time{}, ""
	t.signalToolChange()
}

// noteRefusal keeps why the provider refuses the turn, from the structured lines only: the word of an assistant line or the state of the
// limit. The newest line wins, and an overload is no reason of the login. It reports whether the line is such a refusal. The caller holds mu.
func (t *thread) noteRefusal(line outLine) bool {
	if line.Type == "rate_limit_event" {
		if line.RateLimitInfo == nil {
			return false
		}
		if line.RateLimitInfo.Status != "rejected" {
			if t.refusal == ports.ErrorKindRateLimit {
				t.refusal, t.limitUntil = "", time.Time{}
			}
			return false
		}
		t.refusal, t.limitUntil = ports.ErrorKindRateLimit, time.Time{}
		// The moment is read apart: one the CLI writes another way leaves the refusal known.
		var at float64
		if json.Unmarshal(line.RateLimitInfo.ResetsAt, &at) == nil {
			t.limitUntil = ports.ResetFromUnix(at)
		}
		return true
	}
	var word string
	if len(line.Error) == 0 || json.Unmarshal(line.Error, &word) != nil || word == "" {
		return false
	}
	switch clisupport.ClaudeErrorKind(word) {
	case clisupport.RefusalLimited:
		t.refusal = ports.ErrorKindRateLimit
	case clisupport.RefusalNeedsLogin:
		t.refusal = ports.ErrorKindAuthLost
	case clisupport.RefusalNeedsBilling:
		t.refusal = ports.ErrorKindBilling
	default:
		if word == "overloaded" {
			t.refusal, t.limitUntil = "", time.Time{}
		}
		return false
	}
	return true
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
