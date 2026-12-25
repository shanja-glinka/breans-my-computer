package hostworker

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// listedRuntime lists a fixed state (or fails the list), and its Stop waits for release (when set)
// before it answers stopErr.
type listedRuntime struct {
	ports.WorkSessionRuntime
	live    []orch.LiveWorkSession
	listErr error
	stopErr error
	release chan struct{}
	mu      sync.Mutex
	stops   int
}

func (r *listedRuntime) List(context.Context) ([]orch.LiveWorkSession, error) {
	return r.live, r.listErr
}

func (r *listedRuntime) Stop(context.Context, string) error {
	r.mu.Lock()
	r.stops++
	r.mu.Unlock()
	if r.release != nil {
		<-r.release
	}
	return r.stopErr
}

func (r *listedRuntime) stopCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stops
}

// stopGate makes the runtime's Stop wait until open is called, so that a test can check the holds
// of a pass while its stop is still unanswered. An unanswered stop is not a hold: the proof pass
// records one only once the stop has answered. Cleanup opens the gate too, so a failing test leaves
// no pass blocked. open is safe to call more than once.
func stopGate(t *testing.T, r *listedRuntime) (open func()) {
	t.Helper()
	r.release = make(chan struct{})
	var once sync.Once
	open = func() { once.Do(func() { close(r.release) }) }
	t.Cleanup(open)
	return open
}

func (c *sessionCredentials) heldBy(principal string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.held[principal])
}

func listedFixture(t *testing.T, runtime *listedRuntime) (*WorkSessions, *sessionCredentials) {
	t.Helper()
	root := t.TempDir()
	writeKey(t, root, map[string]any{"key": liveKey, "workspace": liveKey, "executor": "codex", "dir": "/d", "startedMs": 1, "principal": "h-codex"})
	credentials := &sessionCredentials{home: t.TempDir()}
	return sessionFixture(t, root, runtime, credentials), credentials
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// K1: the principal of a session confirmed gone is held before the absence is published, while
// the stop-and-prove pass is still blocked: nothing can be activated or probed in the folder in
// that window. The proof then cleans the state.
func TestVanishedSessionHoldsThePrincipalBeforeItsStopIsProven(t *testing.T) {
	t.Parallel()
	runtime := &listedRuntime{release: make(chan struct{})}
	m, credentials := listedFixture(t, runtime)
	m.report(t.Context())
	if got := credentials.heldBy("h-codex"); !slices.Equal(got, []string{liveKey}) {
		t.Fatalf("held %v right after the report, want the vanished unit", got)
	}
	waitFor(t, "the blocked stop", func() bool { return runtime.stopCount() == 1 })
	if m.key(liveKey) == nil {
		t.Fatal("the state must stay while the stop is unproven")
	}
	close(runtime.release)
	waitFor(t, "the proven stop to clean the state", func() bool { return m.key(liveKey) == nil })
}

// K2: a dead pane is listed, but a dead wrapper does not prove the unit stopped. The principal is
// held and the unit's stop is asked for, with no terminal link up.
func TestRememberedDeadPaneHoldsThePrincipalWithoutATerminalLink(t *testing.T) {
	t.Parallel()
	runtime := &listedRuntime{
		live:    []orch.LiveWorkSession{{Key: liveKey, Alive: false, Phase: orch.WorkPhaseAgent}},
		stopErr: &ports.RecoveryError{Turn: liveKey},
	}
	open := stopGate(t, runtime)
	m, credentials := listedFixture(t, runtime)
	m.report(t.Context()) // no Run, no serve: m.out is nil
	// Checked while the pass's stop is held, so the pass's own hold cannot be counted here.
	if got := credentials.heldBy("h-codex"); !slices.Equal(got, []string{liveKey}) {
		t.Fatalf("held %v, want the dead pane's unit", got)
	}
	waitFor(t, "the stop of the dead pane", func() bool { return runtime.stopCount() >= 1 })
	open()
	waitFor(t, "the pass to end", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return !m.reconciling })
	if m.key(liveKey) == nil {
		t.Fatal("an unproven stop keeps the state")
	}
}

// K3: while the state of the runtime is unknown (the list fails), nothing is held, stopped or
// published.
func TestUnknownRuntimeStateStopsAndHoldsNothing(t *testing.T) {
	t.Parallel()
	runtime := &listedRuntime{listErr: errors.New("legacy work session server unreadable")}
	m, credentials := listedFixture(t, runtime)
	m.report(t.Context())
	m.reconcileLoopOnce(t.Context())
	if got := credentials.heldBy("h-codex"); len(got) != 0 {
		t.Fatalf("held %v for an unknown state", got)
	}
	if runtime.stopCount() != 0 || m.key(liveKey) == nil {
		t.Fatalf("stops %d, state %v: a session of unknown state is neither stopped nor forgotten", runtime.stopCount(), m.key(liveKey))
	}
}

// A live, running session is left alone.
func TestRunningSessionIsNotReconciled(t *testing.T) {
	t.Parallel()
	runtime := &listedRuntime{live: []orch.LiveWorkSession{{Key: liveKey, Alive: true, Phase: orch.WorkPhaseAgent}}}
	m, credentials := listedFixture(t, runtime)
	m.report(t.Context())
	if got := credentials.heldBy("h-codex"); len(got) != 0 || runtime.stopCount() != 0 {
		t.Fatalf("held %v, stops %d for a running session", got, runtime.stopCount())
	}
}
