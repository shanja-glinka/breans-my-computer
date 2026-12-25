package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workbridge"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestCommandPauseRule checks design D4: no pause after a non-empty answer or a held empty one, the poll interval after a failure
// and after an empty answer that came sooner than hold minus grace.
func TestCommandPauseRule(t *testing.T) {
	const poll, hold, grace = 3 * time.Second, 20 * time.Second, time.Second
	cases := []struct {
		name    string
		leased  int
		failed  bool
		elapsed time.Duration
		want    time.Duration
	}{
		{"held success", 2, false, 0, 0},
		{"held empty", 0, false, hold, 0},
		{"held empty at the grace limit", 0, false, hold - grace, 0},
		{"fast empty", 0, false, 10 * time.Millisecond, poll},
		{"just under the grace limit", 0, false, hold - grace - time.Millisecond, poll},
		{"failure of core", 0, true, hold, poll},
	}
	for _, c := range cases {
		if got := commandPause(c.leased, c.failed, c.elapsed, hold, grace, poll); got != c.want {
			t.Errorf("%s: pause = %v, want %v", c.name, got, c.want)
		}
	}
}

// heldProjector answers every poll with no command and counts the polls.
type heldProjector struct {
	polls int
}

// PushEvents is not used by the command loop.
func (p *heldProjector) PushEvents(context.Context, string, []workstate.JournalEvent) (workstate.PushAnswer, error) {
	return workstate.PushAnswer{}, nil
}

// PollCommands answers an empty lease at once, as a Core that does not hold the poll does.
func (p *heldProjector) PollCommands(context.Context, int) ([]workstate.SiteCommand, error) {
	p.polls++
	return nil, nil
}

// AckCommand is not used by the command loop.
func (p *heldProjector) AckCommand(context.Context, workstate.CommandAck) error { return nil }

// Rebind is not used by the command loop.
func (p *heldProjector) Rebind(context.Context, work.Work) error { return nil }

// TestCommandLoopPausesAfterFastEmptyAnswers checks design D4 on the loop: an empty answer that comes at once pauses the poll, so the
// loop does not ask in a tight loop.
func TestCommandLoopPausesAfterFastEmptyAnswers(t *testing.T) {
	store := openHeldStore(t)
	proj := &heldProjector{}
	polls := &pollCounter{Projector: proj}
	site := workruntime.NewSiteCommands(store, store, polls)
	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()
	if err := commandLoop(ctx, site, polls, 100*time.Millisecond, 2*time.Second, clock.NewSystem(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("command loop: %v", err)
	}
	if proj.polls < 2 || proj.polls > 6 {
		t.Fatalf("polls = %d in 350 ms with a 100 ms pause, want 2 to 6", proj.polls)
	}
}

// heldOpenRuns lists the given open runs.
type heldOpenRuns struct {
	runs []worksqlite.OpenRun
}

// OpenRuns returns the given runs.
func (o heldOpenRuns) OpenRuns(_ context.Context, after string, limit int) ([]worksqlite.OpenRun, error) {
	var out []worksqlite.OpenRun
	for _, run := range o.runs {
		if run.ExecutionRequestID > after {
			out = append(out, run)
		}
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// RunChanges supplies no refresh signal for the static fixture.
func (o heldOpenRuns) RunChanges() <-chan struct{} { return nil }

// heldWaiter answers the runs wait with the given answers in order and records the tokens it was asked with; after the answers it
// refuses the wait the way Core does when it does not know it.
type heldWaiter struct {
	mu      sync.Mutex
	answers [][]workbridgev1.RunToken
	asked   [][]workbridgev1.RunToken
}

// askedRuns returns the runs of every call so far.
func (w *heldWaiter) askedRuns() [][]workbridgev1.RunToken {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([][]workbridgev1.RunToken(nil), w.asked...)
}

// WaitRuns records the asked runs and answers the next scripted answer.
func (w *heldWaiter) WaitRuns(_ context.Context, runs []workbridgev1.RunToken, _ int) ([]workbridgev1.RunToken, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked = append(w.asked, append([]workbridgev1.RunToken(nil), runs...))
	i := len(w.asked) - 1
	if i >= len(w.answers) {
		return nil, workbridge.ErrWaitUnsupported
	}
	return w.answers[i], nil
}

// TestRunRunsWaitWakesOnlyTheChangedAttempts checks design D6 and D7: the first answer lists every run, the wait remembers the tokens
// it was given, and a later change wakes the reconciliation of the attempt of that run only. The wait runs until ctx ends, so the test
// reads the two wakes and then stops it.
func TestRunRunsWaitWakesOnlyTheChangedAttempts(t *testing.T) {
	open := heldOpenRuns{runs: []worksqlite.OpenRun{
		{WorkID: "work-1", ExecutionRequestID: "exec-a", RunID: "run-a"},
		{WorkID: "work-1", ExecutionRequestID: "exec-b", RunID: "run-b"},
	}}
	waiter := &heldWaiter{answers: [][]workbridgev1.RunToken{
		{{RunID: "run-a", Token: "a1"}, {RunID: "run-b", Token: "b1"}},
		{{RunID: "run-a", Token: "a2"}},
	}}
	wake := make(chan workruntime.AttemptPoints, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runRunsWait(ctx, open, waiter, wake, clock.NewSystem(), slog.New(slog.DiscardHandler)) }()
	first := recvWake(t, wake)
	if len(first) != 2 {
		t.Fatalf("first wake = %+v, want both attempts", first)
	}
	second := recvWake(t, wake)
	if len(second) != 1 || second[0] != (workruntime.AttemptRef{WorkID: "work-1", ExecutionRequestID: "exec-a", RunID: "run-a"}) {
		t.Fatalf("second wake = %+v, want only exec-a", second)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("runs wait: %v", err)
	}
	asked := waiter.askedRuns()
	if len(asked) < 2 || asked[1][0].Token != "a1" || asked[1][1].Token != "b1" {
		t.Fatalf("the second wait was asked with %+v, want the tokens of the first answer", asked)
	}
}

// TestRunRunsWaitPausesAfterARefusal checks design D6 and the rollout of design fix C: a refused runs wait wakes nothing and asks Core
// again only after its pause, so within a short window it asks once.
func TestRunRunsWaitPausesAfterARefusal(t *testing.T) {
	open := heldOpenRuns{runs: []worksqlite.OpenRun{{WorkID: "work-1", ExecutionRequestID: "exec-a", RunID: "run-a"}}}
	waiter := &heldWaiter{}
	wake := make(chan workruntime.AttemptPoints, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := runRunsWait(ctx, open, waiter, wake, clock.NewSystem(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("runs wait: %v", err)
	}
	if asked := waiter.askedRuns(); len(asked) != 1 || len(wake) != 0 {
		t.Fatalf("asked %d times and woke %d, want one refused call and no wake", len(asked), len(wake))
	}
}

// recvWake receives the next wake of the runs wait, or fails the test when none comes in time.
func recvWake(t *testing.T, wake <-chan workruntime.AttemptPoints) []workruntime.AttemptRef {
	t.Helper()
	select {
	case w := <-wake:
		close(w.Published)
		return w.Refs
	case <-time.After(3 * time.Second):
		t.Fatal("no wake of the runs wait")
	}
	return nil
}

// heldRunStore keeps the runs it is given.
type heldRunStore struct {
	got map[string]string
}

// RecordRunID keeps the run of the request.
func (s *heldRunStore) RecordRunID(_ context.Context, id, run string) error {
	s.got[id] = run
	return nil
}

// heldRunExecutor reports a run on status and fails on cancel.
type heldRunExecutor struct{}

// Start reports no run.
func (heldRunExecutor) Start(_ context.Context, req work.Outgoing) (workstate.ExecutionReport, error) {
	return workstate.ExecutionReport{ExecutionRequestID: req.ExecutionRequestID, Status: workstate.ExecutionRunning}, nil
}

// Status reports the run run-9.
func (heldRunExecutor) Status(_ context.Context, id string) (workstate.ExecutionReport, error) {
	return workstate.ExecutionReport{ExecutionRequestID: id, Status: workstate.ExecutionRunning, RunID: "run-9"}, nil
}

// Cancel fails.
func (heldRunExecutor) Cancel(context.Context, string) (workstate.ExecutionReport, error) {
	return workstate.ExecutionReport{}, errors.New("unreachable")
}

// TestRunIDRecorderKeepsTheReportedRuns checks design D6: a report that names a run keeps it, and a report without one or a failed
// call keeps nothing.
func TestRunIDRecorderKeepsTheReportedRuns(t *testing.T) {
	st := &heldRunStore{got: map[string]string{}}
	rec := runIDRecorder{Executor: heldRunExecutor{}, store: st, logger: slog.New(slog.DiscardHandler)}
	ctx := context.Background()
	if _, err := rec.Start(ctx, work.Outgoing{ExecutionRequestID: "exec-1"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := rec.Status(ctx, "exec-1"); err != nil {
		t.Fatalf("status: %v", err)
	}
	if _, err := rec.Cancel(ctx, "exec-2"); err == nil {
		t.Fatal("cancel did not fail")
	}
	if len(st.got) != 1 || st.got["exec-1"] != "run-9" {
		t.Fatalf("kept runs = %v, want only exec-1 with run-9", st.got)
	}
}

// openHeldStore opens a work store in a fresh data directory.
func openHeldStore(t *testing.T) *worksqlite.Store {
	t.Helper()
	return openHeldStoreWithClock(t, clock.NewSystem())
}

func openHeldStoreWithClock(t *testing.T, clk ports.Clock) *worksqlite.Store {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod data dir: %v", err)
	}
	store, err := worksqlite.Open(t.Context(), dir, clk)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// heldStart is an executor that accepts every start, reports the attempt running and sends the time of each start on started.
type heldStart struct {
	started chan time.Time
}

// Start accepts the attempt and sends the time of the start.
func (e *heldStart) Start(_ context.Context, req work.Outgoing) (workstate.ExecutionReport, error) {
	select {
	case e.started <- time.Now():
	default:
	}
	return workstate.ExecutionReport{ExecutionRequestID: req.ExecutionRequestID, Status: workstate.ExecutionRunning}, nil
}

// Status reports the attempt running.
func (e *heldStart) Status(_ context.Context, id string) (workstate.ExecutionReport, error) {
	return workstate.ExecutionReport{ExecutionRequestID: id, Status: workstate.ExecutionRunning}, nil
}

// Cancel reports the attempt running.
func (e *heldStart) Cancel(_ context.Context, id string) (workstate.ExecutionReport, error) {
	return workstate.ExecutionReport{ExecutionRequestID: id, Status: workstate.ExecutionRunning}, nil
}

// heldWork is the work of the held tests: one participant, one item to accept.
func heldWork() work.Work {
	return work.Work{
		ID: "work-1", OwnerID: "owner", RepresentativeID: "alice",
		Participants:   []work.Participant{{ID: "alice", AgentID: "agent-a"}},
		ConfigRevision: "rev-1",
		Limits:         work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 3},
	}
}

// registerHeldWork registers the work and confirms the registration with exec.
func registerHeldWork(t *testing.T, store *worksqlite.Store, exec workstate.Executor) {
	t.Helper()
	ctx := context.Background()
	if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: heldWork()}); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, err := workruntime.NewDeliver(store, store, acceptingRegistrar{}, exec, workruntime.NewRecordResult(store)).Execute(ctx); err != nil {
		t.Fatalf("confirm registration: %v", err)
	}
}

// acceptItem applies the owner's accept of item-1 to the work, as a command does.
func acceptItem(t *testing.T, store *worksqlite.Store) {
	t.Helper()
	accept := work.AcceptMessageInput{ItemID: "item-1", MessageID: "msg-1", AuthorID: "human", Text: "write", AddressedTo: "alice"}
	if _, err := workruntime.NewCommand(store).Execute(context.Background(), workruntime.CommandRequest{WorkID: "work-1", CommandID: "accept-1", Actor: "human", Origin: threadcore.OriginHuman, Op: accept}); err != nil {
		t.Fatalf("accept: %v", err)
	}
}

// TestOpenRunsListsTheRunOfEachOpenAttempt checks design D6 on the store: an open attempt is listed once Core reported its run, and a
// later run replaces the earlier one.
func TestOpenRunsListsTheRunOfEachOpenAttempt(t *testing.T) {
	ctx := context.Background()
	store := openHeldStore(t)
	exec := &heldStart{started: make(chan time.Time, 4)}
	registerHeldWork(t, store, exec)
	acceptItem(t, store)
	if _, err := testSchedule(store).Execute(ctx, workruntime.ScheduleRequest{WorkID: "work-1", Origin: threadcore.OriginSystem}); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	if _, err := workruntime.NewDeliver(store, store, acceptingRegistrar{}, exec, workruntime.NewRecordResult(store)).Execute(ctx); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	st, err := store.Load(ctx, "work-1")
	if err != nil || len(st.Attempts) != 1 {
		t.Fatalf("load: attempts %d, err %v", len(st.Attempts), err)
	}
	execID := st.Attempts[0].ExecutionRequestID
	if runs, err := store.OpenRuns(ctx, "", 64); err != nil || len(runs) != 0 {
		t.Fatalf("open runs before a run is known: %v, err %v", runs, err)
	}
	if err := store.RecordRunID(ctx, execID, "run-1"); err != nil {
		t.Fatalf("record run: %v", err)
	}
	if err := store.RecordRunID(ctx, execID, "run-2"); err != nil {
		t.Fatalf("record second run: %v", err)
	}
	runs, err := store.OpenRuns(ctx, "", 64)
	if err != nil {
		t.Fatalf("open runs: %v", err)
	}
	want := worksqlite.OpenRun{WorkID: "work-1", ExecutionRequestID: execID, RunID: "run-2"}
	if len(runs) != 1 || runs[0] != want {
		t.Fatalf("open runs = %+v, want %+v", runs, want)
	}
}

// TestSchedulerStartsAnAttemptAtOnceAfterACommand checks design D9 and the latency goal: a command applied locally reaches the
// executor within 300 ms, without waiting for the one second delivery tick, and an idle scheduler commits nothing.
func TestSchedulerStartsAnAttemptAtOnceAfterACommand(t *testing.T) {
	store := openHeldStore(t)
	exec := &heldStart{started: make(chan time.Time, 4)}
	registerHeldWork(t, store, exec)
	cfg := config.WorkCoreConfig{ScheduleInterval: time.Hour, DeliverInterval: time.Hour, ReconcileInterval: time.Hour}
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	wakes := schedWakes{changes: store.Changes()}
	go func() {
		done <- runSchedulerWithNotes(runCtx, store, withCoreRoutes(store, exec), acceptingRegistrar{}, cfg, workruntime.NewNotes(), nil, wakes, slog.New(slog.DiscardHandler))
	}()
	time.Sleep(50 * time.Millisecond)
	t0 := time.Now()
	acceptItem(t, store)
	select {
	case at := <-exec.started:
		if d := at.Sub(t0); d > 300*time.Millisecond {
			t.Fatalf("the attempt started %v after the command, want within 300 ms", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the attempt did not start after the command")
	}
	quiet := store.Changes()
	time.Sleep(100 * time.Millisecond)
	select {
	case <-quiet:
	default:
	}
	select {
	case <-quiet:
		t.Fatal("an idle scheduler kept committing: a pass wakes itself")
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("scheduler: %v", err)
	}
}
