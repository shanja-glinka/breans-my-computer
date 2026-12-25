package hostworker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// M1: a report taken between the stop and the start of a restart sees the key absent, but the key
// is busy: nothing is published and nothing is held. After the restart the report lists it alive.
func TestReportDuringARestartPublishesNoAbsence(t *testing.T) {
	t.Parallel()
	const key = "a1b2c3d4e5f6a7b8"
	m, _ := startManager(t)
	r := &interleavedRuntime{live: true}
	m.cfg.Runtime = r
	out := make(chan ws1.Frame, 8)
	m.mu.Lock()
	m.out = out
	m.starts[key] = startArgs{args: ws1.StartArgs{SessionID: "s", Key: key, Executor: "codex", Profile: orch.WorkProfileRead, Task: "t", ResumeNativeID: "n"}, principal: "laptop-codex"}
	m.keys[key] = &keyState{Key: key, Principal: "laptop-codex", Workspace: key}
	m.mu.Unlock()
	var inside, heldInside int
	r.hook = func() {
		m.report(context.Background())
		inside = len(out)
		m.mu.Lock()
		if m.vanishedHeld[key] {
			heldInside++
		}
		m.mu.Unlock()
	}
	if !m.restartFresh(t.Context(), key) {
		t.Fatal("the failed resume was not restarted")
	}
	if inside != 0 || heldInside != 0 {
		t.Fatalf("%d frames published and %d holds recorded for a key between its restart's stop and start", inside, heldInside)
	}
	m.report(t.Context())
	select {
	case frame := <-out:
		if len(frame.Sessions) != 1 || frame.Sessions[0].Key != key || !frame.Sessions[0].Alive {
			t.Fatalf("frame %+v: want the restarted session alive", frame.Sessions)
		}
	default:
		t.Fatal("nothing published after the restart")
	}
}

// M1: a failed listing is an unknown state: nothing is published, and the next report publishes
// what a successful listing says.
func TestFailedListingPublishesNothing(t *testing.T) {
	t.Parallel()
	runtime := &listedRuntime{listErr: errors.New("tmux server unreadable")}
	m, credentials := listedFixture(t, runtime)
	out := make(chan ws1.Frame, 2)
	m.mu.Lock()
	m.out = out
	m.mu.Unlock()
	m.report(t.Context())
	if len(out) != 0 || len(credentials.heldBy("h-codex")) != 0 {
		t.Fatalf("%d frames published, holds %v, for an unknown state", len(out), credentials.heldBy("h-codex"))
	}
}

// N1: a busy key listed with a dead pane (its wrapper died mid-restart) is not published as dead
// and holds nothing while the transition runs; once it ends, the normal hold and proof run.
func TestBusyKeyWithADeadPanePublishesNothingUntilTheTransitionEnds(t *testing.T) {
	t.Parallel()
	runtime := &listedRuntime{
		live:    []orch.LiveWorkSession{{Key: liveKey, Alive: false, Phase: orch.WorkPhaseAgent}},
		stopErr: &ports.RecoveryError{Turn: liveKey},
	}
	open := stopGate(t, runtime)
	m, credentials := listedFixture(t, runtime)
	out := make(chan ws1.Frame, 4)
	m.mu.Lock()
	m.out = out
	m.mu.Unlock()
	end := m.beginKey(liveKey)
	m.report(t.Context())
	if len(out) != 0 || len(credentials.heldBy("h-codex")) != 0 || runtime.stopCount() != 0 {
		t.Fatalf("%d frames, holds %v, stops %d during the transition", len(out), credentials.heldBy("h-codex"), runtime.stopCount())
	}
	end()
	m.report(t.Context())
	// Checked while the pass's stop is held: once the stop is answered, the pass
	// records its own hold of the same unit, and the count would include it.
	if got := credentials.heldBy("h-codex"); len(got) != 1 || got[0] != liveKey {
		t.Fatalf("held %v after the transition, want the dead pane's unit", got)
	}
	if len(out) != 1 {
		t.Fatalf("%d frames after the transition, want the normal report", len(out))
	}
	waitFor(t, "the stop of the dead pane", func() bool { return runtime.stopCount() >= 1 })
	open()
	waitFor(t, "the pass to end", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return !m.reconciling })
}

// hungRuntime's listing waits for its context, as a hung tmux server does.
type hungRuntime struct {
	ports.WorkSessionRuntime
	lists atomic.Int32
}

func (r *hungRuntime) List(ctx context.Context) ([]orch.LiveWorkSession, error) {
	r.lists.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

// M2: a listing that never answers ends at the configured deadline as an unknown state: nothing
// is published or held, and a start or stop waiting to mark its key proceeds (the start itself
// fails at its own listing's deadline).
func TestHungListingEndsAtTheDeadlineAndDoesNotBlockStartAndStop(t *testing.T) {
	t.Parallel()
	runtime := &hungRuntime{}
	m, credentials := listedFixture(t, &listedRuntime{})
	m.cfg.Runtime = runtime
	m.cfg.ListTimeout = 100 * time.Millisecond
	out := make(chan ws1.Frame, 2)
	m.mu.Lock()
	m.out = out
	m.mu.Unlock()
	reported := make(chan struct{})
	go func() { m.report(context.Background()); close(reported) }()
	waitFor(t, "the listing to start", func() bool { return runtime.lists.Load() == 1 })
	marked := make(chan struct{})
	go func() { m.beginKey(liveKey)(); close(marked) }()
	for name, done := range map[string]chan struct{}{"report": reported, "mark": marked} {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not return after the listing deadline", name)
		}
	}
	if len(out) != 0 || len(credentials.heldBy("h-codex")) != 0 {
		t.Fatalf("%d frames published, holds %v, for a timed-out listing", len(out), credentials.heldBy("h-codex"))
	}
	if reason := m.launch(t.Context(), "h-codex", ports.PrincipalInfo{ID: "h-codex"}, ws1.StartArgs{Key: liveKey}, ""); reason != "start_failed" {
		t.Fatalf("a start behind a hung listing returned %q, want start_failed at the deadline", reason)
	}
}
