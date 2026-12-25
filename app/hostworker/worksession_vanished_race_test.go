package hostworker

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// interleavedRuntime lists a session that is live between Start and Stop, and runs hook inside
// Stop, after the session is gone and before anything starts it again.
type interleavedRuntime struct {
	ports.WorkSessionRuntime
	mu     sync.Mutex
	live   bool
	stops  int
	starts int
	hook   func()
}

func (r *interleavedRuntime) List(context.Context) ([]orch.LiveWorkSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live {
		return []orch.LiveWorkSession{{Key: "a1b2c3d4e5f6a7b8", Alive: true, Phase: orch.WorkPhaseAgent}}, nil
	}
	return nil, nil
}

func (r *interleavedRuntime) Start(context.Context, ports.WorkSessionSpec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.live, r.starts = true, r.starts+1
	return nil
}

func (r *interleavedRuntime) Stop(context.Context, string) error {
	r.mu.Lock()
	r.live, r.stops = false, r.stops+1
	hook := r.hook
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

// L1: a reconciliation that runs between the stop and the new start of a restarted key sees an
// empty list, but the key is busy: no hold is recorded for it (a hold would stick to the running
// session, or make the gate declare the key absent and refuse the new start), and the session
// ends up running.
func TestReconciliationBetweenARestartsStopAndStartHoldsNothing(t *testing.T) {
	t.Parallel()
	const key = "a1b2c3d4e5f6a7b8"
	m, _ := startManager(t)
	r := &interleavedRuntime{live: true}
	m.cfg.Runtime = r
	m.mu.Lock()
	m.starts[key] = startArgs{args: ws1.StartArgs{SessionID: "s", Key: key, Executor: "codex", Profile: orch.WorkProfileRead, Task: "t", ResumeNativeID: "n"}, principal: "laptop-codex"}
	m.keys[key] = &keyState{Key: key, Principal: "laptop-codex", Workspace: key}
	m.mu.Unlock()
	var heldInside bool
	r.hook = func() {
		m.reconcileLoopOnce(context.Background())
		m.mu.Lock()
		heldInside = m.vanishedHeld[key]
		m.mu.Unlock()
	}
	if !m.restartFresh(t.Context(), key) {
		t.Fatal("the failed resume was not restarted")
	}
	if heldInside {
		t.Fatal("a hold was recorded for a key between its restart's stop and start")
	}
	m.reconcileLoopOnce(t.Context())
	m.mu.Lock()
	held := m.vanishedHeld[key]
	m.mu.Unlock()
	if held || r.stops != 1 || r.starts != 1 {
		t.Fatalf("held %v, stops %d, starts %d: the restarted session runs and nothing else was stopped", held, r.stops, r.starts)
	}
}

// L1: a key with a start, restart or stop in progress is skipped while it is busy and
// reconciled once the work ends.
func TestBusyKeyIsSkippedByReconciliation(t *testing.T) {
	t.Parallel()
	runtime := &listedRuntime{}
	m, credentials := listedFixture(t, runtime)
	end := m.beginKey(liveKey)
	m.reconcileLoopOnce(t.Context())
	if got := credentials.heldBy("h-codex"); len(got) != 0 {
		t.Fatalf("held %v for a busy key", got)
	}
	end()
	m.reconcileLoopOnce(t.Context())
	if got := credentials.heldBy("h-codex"); !slices.Equal(got, []string{liveKey}) {
		t.Fatalf("held %v after the work ended, want the vanished unit", got)
	}
	waitFor(t, "the pass to end", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return !m.reconciling })
}

// blockingHolder is credentials whose Unproven waits, so a caller can be paused between its
// detection and the end of its hold.
type blockingHolder struct {
	*sessionCredentials
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingHolder) Unproven(ctx context.Context, principal string, err error) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	b.sessionCredentials.Unproven(ctx, principal, err)
}

// L2: the first caller is paused inside its hold. A second report must not publish the absence
// before the hold exists: it waits for the first, then publishes without a second hold.
func TestSecondReportDoesNotPublishAnAbsenceBeforeTheHoldExists(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeKey(t, root, map[string]any{"key": liveKey, "workspace": liveKey, "executor": "codex", "dir": "/d", "startedMs": 1, "principal": "h-codex"})
	holder := &blockingHolder{sessionCredentials: &sessionCredentials{home: t.TempDir()}, entered: make(chan struct{}), release: make(chan struct{})}
	m := sessionFixture(t, root, &listedRuntime{}, holder)
	out := make(chan ws1.Frame, 8)
	m.mu.Lock()
	m.out = out
	m.mu.Unlock()
	first, second := make(chan struct{}), make(chan struct{})
	go func() { m.report(context.Background()); close(first) }()
	<-holder.entered
	go func() { m.report(context.Background()); close(second) }()
	select {
	case <-second:
		t.Fatal("a second report returned (and published) before the first hold was recorded")
	case <-time.After(150 * time.Millisecond):
	}
	if len(out) != 0 {
		t.Fatalf("%d frames published before the hold existed", len(out))
	}
	close(holder.release)
	<-first
	<-second
	if got := holder.heldBy("h-codex"); !slices.Equal(got, []string{liveKey}) {
		t.Fatalf("held %v, want one hold of the vanished unit", got)
	}
	waitFor(t, "the pass to end", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return !m.reconciling })
}
