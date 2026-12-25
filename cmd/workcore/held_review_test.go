package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workbridge"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type blockingCancelExecutor struct {
	heldStart
	statuses     chan struct{}
	cancels      chan struct{}
	safetyReads  chan string
	outboxCancel chan struct{}
	release      chan struct{}
}

type runWrites struct {
	*worksqlite.Store
	writes int
}

// RecordRunID counts attempts to write the binding through the production executor wrapper.
func (s *runWrites) RecordRunID(ctx context.Context, id, run string) error {
	s.writes++
	return s.Store.RecordRunID(ctx, id, run)
}

func TestPointStatusDoesNotRewriteItsKnownRun(t *testing.T) {
	store := openHeldStore(t)
	const workID = "work-1"
	id := addWatchedAttempt(t, store, workID)
	results := workruntime.NewRecordResult(store)
	if _, err := workruntime.NewDeliver(store, store, acceptingRegistrar{}, heldRunExecutor{}, results).Execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordRunID(t.Context(), id, "run-9"); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	writes := &runWrites{Store: store}
	exec := runIDRecorder{Executor: heldRunExecutor{}, store: writes, logger: logger}
	timings := make(chan workruntime.DispatchTiming, 1)
	dispatch := workruntime.NewDispatch(workruntime.NewReconcile(store, store, exec, results), clock.NewSystem(), logger).
		WithTiming(func(timing workruntime.DispatchTiming) { timings <- timing }).
		WithCurrentRun(func(ctx context.Context, ref workruntime.AttemptRef) (bool, error) {
			return currentOpenRun(ctx, store, ref)
		})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	points := make(chan workruntime.AttemptPoints, 1)
	points <- workruntime.AttemptPoints{Refs: []workruntime.AttemptRef{{WorkID: workID, ExecutionRequestID: id, RunID: "run-9"}}}
	done := make(chan error, 1)
	go func() { done <- dispatch.Run(ctx, points) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("dispatcher: %v", err)
		}
	}()
	select {
	case timing := <-timings:
		if writes.writes != 0 {
			t.Fatalf("known run was written %d times", writes.writes)
		}
		if len(timing.Results) != 1 || !timing.Results[0].AppliedAt.IsZero() {
			t.Fatalf("running response was counted as applied: %+v", timing.Results)
		}
	case <-ctx.Done():
		t.Fatal("point status did not finish")
	}
}

type reviewStatusExecutor struct {
	heldStart
	read func(context.Context, string) (workstate.ExecutionReport, error)
}

func (e *reviewStatusExecutor) Status(ctx context.Context, id string) (workstate.ExecutionReport, error) {
	return e.read(ctx, id)
}

type reviewResultClock struct {
	ctx    context.Context
	arm    <-chan struct{}
	inside chan<- struct{}
	resume <-chan struct{}
}

// Now can pause SQLite after the result transition has run and before the transaction commits.
func (c reviewResultClock) Now() time.Time {
	select {
	case <-c.arm:
		close(c.inside)
		select {
		case <-c.resume:
		case <-c.ctx.Done():
		}
	default:
	}
	return time.Now()
}

func runReviewDispatch(ctx context.Context, t *testing.T, d *workruntime.Dispatch) (points chan workruntime.AttemptPoints, timings <-chan workruntime.DispatchTiming) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	points = make(chan workruntime.AttemptPoints)
	updates := make(chan workruntime.DispatchTiming, 8)
	d.WithTiming(func(timing workruntime.DispatchTiming) { updates <- timing })
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx, points) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("dispatcher: %v", err)
		}
	})
	return points, updates
}

func nextReviewTiming(ctx context.Context, t *testing.T, timings <-chan workruntime.DispatchTiming) workruntime.DispatchTimingResult {
	t.Helper()
	select {
	case timing := <-timings:
		if len(timing.Results) != 1 {
			t.Fatalf("expected one result for the assignment, got %+v", timing)
		}
		return timing.Results[0]
	case <-ctx.Done():
		t.Fatal("result assignment did not finish")
		return workruntime.DispatchTimingResult{}
	}
}

func TestNewPointAfterResultTransitionSupersedesRunlessLongReply(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	arm, inside, resume := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	store := openHeldStoreWithClock(t, reviewResultClock{ctx: ctx, arm: arm, inside: inside, resume: resume})
	const workID, runID = "old-result", "run-current"
	id := addWatchedAttempt(t, store, workID)
	results := workruntime.NewRecordResult(store)
	exec := &reviewStatusExecutor{}
	calls := 0
	exec.read = func(_ context.Context, id string) (workstate.ExecutionReport, error) {
		calls++
		switch calls {
		case 1:
			return workstate.ExecutionReport{ExecutionRequestID: id, Status: workstate.ExecutionRunning}, nil
		case 2, 3:
			return workstate.ExecutionReport{}, context.DeadlineExceeded
		case 4:
			return workstate.ExecutionReport{ExecutionRequestID: id, Status: workstate.ExecutionUnknownEffect, Reason: "stale long reply"}, nil
		default:
			return workstate.ExecutionReport{ExecutionRequestID: id, RunID: runID, Status: workstate.ExecutionSucceeded, Result: "fresh"}, nil
		}
	}
	if _, err := workruntime.NewDeliver(store, store, acceptingRegistrar{}, exec, results).Execute(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordRunID(ctx, id, runID); err != nil {
		t.Fatal(err)
	}
	d := workruntime.NewDispatch(workruntime.NewReconcile(store, store, exec, results), clock.NewSystem(), slog.New(slog.DiscardHandler))
	points, timings := runReviewDispatch(ctx, t, d)
	rearmed := make(chan struct{}, 1)
	watch := runWaitFunc(func(ctx context.Context, page []workbridgev1.RunToken, _ int) ([]workbridgev1.RunToken, error) {
		switch page[0].Token {
		case "":
			return []workbridgev1.RunToken{{RunID: runID, Token: "before"}}, nil
		case "before":
			select {
			case <-inside:
				return []workbridgev1.RunToken{{RunID: runID, Token: "after"}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case "after":
			select {
			case rearmed <- struct{}{}:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	watchDone := make(chan error, 1)
	go func() {
		watchDone <- runRunsWait(ctx, store, watch, points, clock.NewSystem(), slog.New(slog.DiscardHandler))
	}()
	t.Cleanup(func() {
		if err := <-watchDone; err != nil {
			t.Errorf("watcher: %v", err)
		}
	})
	nextReviewTiming(ctx, t, timings)
	arm <- struct{}{}
	if err := d.Safety(ctx, []string{workID}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-rearmed:
	case <-ctx.Done():
		t.Fatal("watcher did not start its next hold before the old result could commit")
	}
	close(resume)
	for range 2 {
		nextReviewTiming(ctx, t, timings)
	}
	if old := nextReviewTiming(ctx, t, timings); !old.AppliedAt.IsZero() {
		t.Fatal("the runless long reply committed after its observation was superseded")
	}
	if fresh := nextReviewTiming(ctx, t, timings); fresh.AppliedAt.IsZero() {
		t.Fatal("the newer point did not apply its result")
	}
	st, err := store.Load(ctx, workID)
	if err != nil || len(st.Attempts) != 1 || st.Attempts[0].Result == nil || st.Attempts[0].Result.Text != "fresh" {
		t.Fatalf("expected the fresh result, got %+v, %v", st.Attempts, err)
	}
}

func TestOtherAttemptRunIDDoesNotInvalidatePointResult(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	store := openHeldStore(t)
	const workID, runID = "first-work", "first-run"
	first := addWatchedAttempt(t, store, workID)
	second := addWatchedAttempt(t, store, "second-work")
	results := workruntime.NewRecordResult(store)
	exec := &reviewStatusExecutor{read: func(_ context.Context, id string) (workstate.ExecutionReport, error) {
		return workstate.ExecutionReport{ExecutionRequestID: id, RunID: runID, Status: workstate.ExecutionSucceeded, Result: "done"}, nil
	}}
	if _, err := workruntime.NewDeliver(store, store, acceptingRegistrar{}, exec, results).Execute(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordRunID(ctx, first, runID); err != nil {
		t.Fatal(err)
	}
	d := workruntime.NewDispatch(workruntime.NewReconcile(store, store, exec, results), clock.NewSystem(), slog.New(slog.DiscardHandler)).
		WithCurrentRun(func(ctx context.Context, ref workruntime.AttemptRef) (bool, error) {
			current, err := currentOpenRun(ctx, store, ref)
			if err != nil || !current {
				return current, err
			}
			return current, store.RecordRunID(ctx, second, "second-run")
		})
	points, timings := runReviewDispatch(ctx, t, d)
	select {
	case points <- workruntime.AttemptPoints{Refs: []workruntime.AttemptRef{{WorkID: workID, ExecutionRequestID: first, RunID: runID}}}:
	case <-ctx.Done():
		t.Fatal("dispatcher did not accept the point")
	}
	if result := nextReviewTiming(ctx, t, timings); result.ExecutionRequestID != first || result.AppliedAt.IsZero() {
		t.Fatalf("the other attempt's binding write delayed the first result: %+v", result)
	}
}

// Status reports that startup reconciliation reached the executor.
func (e *blockingCancelExecutor) Status(ctx context.Context, id string) (workstate.ExecutionReport, error) {
	select {
	case e.statuses <- struct{}{}:
	default:
	}
	if _, safety, _ := workruntime.ReconcileCall(ctx); safety {
		select {
		case e.safetyReads <- id:
		default:
		}
	}
	return e.heldStart.Status(ctx, id)
}

// Cancel holds the outbox send open so the test can submit a concurrent point signal.
func (e *blockingCancelExecutor) Cancel(ctx context.Context, id string) (workstate.ExecutionReport, error) {
	e.cancels <- struct{}{}
	if ref, _, _ := workruntime.ReconcileCall(ctx); ref.ExecutionRequestID == "" {
		select {
		case e.outboxCancel <- struct{}{}:
		default:
		}
	}
	select {
	case <-e.release:
		return workstate.ExecutionReport{ExecutionRequestID: id, Status: workstate.ExecutionCancelled}, nil
	case <-ctx.Done():
		return workstate.ExecutionReport{}, ctx.Err()
	}
}

func TestSchedulerRunsSafetyAndTimersDuringOutboxCancel(t *testing.T) {
	store := openHeldStore(t)
	const stopped, dutyWork, event = "stop-work", "duty-work", "due"
	addWatchedAttempt(t, store, stopped)
	safetyID := addWatchedAttempt(t, store, "safety-work")
	registerTimerCLIWork(t, store, dutyWork, "owner")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	exec := &blockingCancelExecutor{
		cancels: make(chan struct{}, 16), safetyReads: make(chan string, 16),
		outboxCancel: make(chan struct{}, 1), release: make(chan struct{}),
	}
	registrar := acceptingRegistrar{}
	if _, err := workruntime.NewDeliver(store, store, registrar, exec, workruntime.NewRecordResult(store)).Execute(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := workruntime.NewCommand(store).Execute(ctx, workruntime.CommandRequest{
		WorkID: stopped, CommandID: "stop", Actor: "owner", Origin: threadcore.OriginHuman,
		Op: work.StopInput{ItemID: "item", ActorID: "owner"},
	}); err != nil {
		t.Fatal(err)
	}
	const interval = 50 * time.Millisecond
	cfg := config.WorkCoreConfig{ScheduleInterval: interval, DeliverInterval: interval, ReconcileInterval: interval}
	done := make(chan error, 1)
	go func() {
		done <- runSchedulerWithNotes(ctx, store, withCoreRoutes(store, exec), registrar, cfg, workruntime.NewNotes(), nil, schedWakes{}, slog.New(slog.DiscardHandler))
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("scheduler: %v", err)
		}
	}()
	select {
	case <-exec.outboxCancel:
	case <-ctx.Done():
		t.Fatal("startup outbox cancel did not start")
	}
	now := time.Now()
	if _, err := store.ScheduleTimer(ctx, dutyWork, event, "check again", now.Add(2*interval), now); err != nil {
		t.Fatal(err)
	}
	waitHeldCondition(t, func() bool {
		timer, err := store.Timer(ctx, dutyWork, event)
		return err == nil && timer.Status == workstate.TimerStatusDelivered
	})
	waitHeldCondition(t, func() bool {
		select {
		case id := <-exec.safetyReads:
			return id == safetyID
		default:
			return false
		}
	})
	if duplicates := len(exec.cancels); duplicates != 1 {
		t.Fatalf("cancel called %d times while its first request was blocked", duplicates)
	}
	close(exec.release)
	waitHeldCondition(t, func() bool {
		pending, err := store.Pending(ctx, 10)
		return err == nil && !slices.ContainsFunc(pending, func(p workstate.Pending) bool {
			return p.Outgoing.Kind == work.OutgoingCancel
		})
	})
}

func TestSchedulerSerializesPendingOutboxCancelAndPoint(t *testing.T) {
	store := openHeldStore(t)
	req := addWatchedAttempt(t, store, "work-1")
	exec := &blockingCancelExecutor{statuses: make(chan struct{}, 1), cancels: make(chan struct{}, 8), release: make(chan struct{})}
	reg := acceptingRegistrar{}
	if _, err := workruntime.NewDeliver(store, store, reg, exec, workruntime.NewRecordResult(store)).Execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	points := make(chan workruntime.AttemptPoints, 1)
	done := make(chan error, 1)
	cfg := config.WorkCoreConfig{ScheduleInterval: time.Hour, DeliverInterval: time.Hour, ReconcileInterval: time.Hour}
	go func() {
		done <- runSchedulerWithNotes(ctx, store, withCoreRoutes(store, exec), reg, cfg, workruntime.NewNotes(), nil,
			schedWakes{changes: store.Changes(), attempts: points}, slog.New(slog.DiscardHandler))
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("scheduler: %v", err)
		}
	})
	select {
	case <-exec.statuses:
	case <-ctx.Done():
		t.Fatal("startup status did not start")
	}
	if _, err := workruntime.NewCommand(store).Execute(ctx, workruntime.CommandRequest{
		WorkID: "work-1", CommandID: "stop", Actor: "owner", Origin: threadcore.OriginHuman,
		Op: work.StopInput{ItemID: "item", ActorID: "owner"},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exec.cancels:
	case <-ctx.Done():
		t.Fatal("pending outbox cancel did not start")
	}
	if out, err := store.Pending(ctx, 10); err != nil || len(out) != 1 || out[0].Outgoing.Kind != work.OutgoingCancel {
		t.Fatalf("pending outbox while the send waits: %+v, %v", out, err)
	}
	points <- workruntime.AttemptPoints{Refs: []workruntime.AttemptRef{{WorkID: "work-1", ExecutionRequestID: req}}}
	select {
	case <-exec.cancels:
		t.Fatal("point reconciliation repeated the in-flight cancel")
	case <-time.After(300 * time.Millisecond):
	}
	close(exec.release)
	waitHeldCondition(t, func() bool {
		pending, err := store.Pending(ctx, 10)
		return err == nil && len(pending) == 0
	})
}

func TestCancelledPageCannotReplaceCurrentToken(t *testing.T) {
	for _, tc := range []struct {
		name, stale string
		late        bool
	}{
		{"older-first", "t2", false}, {"older-last", "t2", true}, {"empty-last", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			wake := make(chan workruntime.AttemptPoints, 3)
			w := &runWatch{
				ids: []string{"run"}, tokens: map[string]string{"run": "t1"},
				refs: map[string][]workruntime.AttemptRef{"run": {{WorkID: "work", ExecutionRequestID: "exec"}}},
				wake: wake, clk: clock.NewSystem(), waits: runWaitFunc(func(ctx context.Context, _ []workbridgev1.RunToken, _ int) ([]workbridgev1.RunToken, error) {
					<-ctx.Done()
					return nil, ctx.Err()
				}),
			}
			f := &heldFan{ctx: ctx, w: w, done: make(chan pageDone), pages: []*heldPage{{gen: 2, running: true}}, gen: 2}
			asked := []workbridgev1.RunToken{{RunID: "run", Token: "t1"}}
			old := pageDone{gen: 1, asked: asked, reply: []workbridgev1.RunToken{{RunID: "run", Token: tc.stale}}}
			current := pageDone{gen: 2, asked: asked, reply: []workbridgev1.RunToken{{RunID: "run", Token: "t3"}}}
			if tc.late {
				f.answer(current)
				f.answer(old)
			} else {
				f.answer(old)
				f.answer(current)
			}
			if w.tokens["run"] != "t1" || len(wake) != 1 {
				t.Fatalf("token = %q, notifications = %d before publication, want t1 and one notification", w.tokens["run"], len(wake))
			}
			recvWake(t, wake)
			select {
			case publication := <-f.done:
				f.answer(publication)
			case <-time.After(time.Second):
				t.Fatal("page did not acknowledge publication")
			}
			if w.tokens["run"] != "t3" || len(wake) != 0 {
				t.Fatalf("token = %q, notifications = %d, want t3 alone", w.tokens["run"], len(wake))
			}
		})
	}
}

func TestCompletedPageCancelsItsRequestContext(t *testing.T) {
	open := &signalOpenRuns{runs: pagedRunsOf(1)}
	first := make(chan context.Context, 1)
	wait := runWaitFunc(func(ctx context.Context, page []workbridgev1.RunToken, _ int) ([]workbridgev1.RunToken, error) {
		if page[0].Token == "" {
			first <- ctx
			return []workbridgev1.RunToken{{RunID: page[0].RunID, Token: "t1"}}, nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wake := make(chan workruntime.AttemptPoints, 1)
	go func() { _ = runRunsWait(ctx, open, wait, wake, clock.NewSystem(), slog.New(slog.DiscardHandler)) }()
	recvWake(t, wake)
	select {
	case <-(<-first).Done():
	case <-time.After(500 * time.Millisecond):
		t.Fatal("completed request still has a live child context")
	}
}

func TestUnknownRunDoesNotDelayKnownRunOnSamePage(t *testing.T) {
	open := &signalOpenRuns{runs: pagedRunsOf(2)}
	known, unknown := open.runs[0].RunID, open.runs[1].RunID
	wait := runWaitFunc(func(ctx context.Context, page []workbridgev1.RunToken, _ int) ([]workbridgev1.RunToken, error) {
		if page[0].Token == "" {
			return []workbridgev1.RunToken{{RunID: known, Token: "t1"}, {RunID: unknown}}, nil
		}
		if len(page) == 1 && page[0].Token == "t1" {
			return []workbridgev1.RunToken{{RunID: known, Token: "t2"}}, nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wake := make(chan workruntime.AttemptPoints, 4)
	go func() { _ = runRunsWait(ctx, open, wait, wake, clock.NewSystem(), slog.New(slog.DiscardHandler)) }()
	recvWake(t, wake)
	select {
	case batch := <-wake:
		close(batch.Published)
		refs := batch.Refs
		if len(refs) != 1 || refs[0].ExecutionRequestID != open.runs[0].ExecutionRequestID || refs[0].Baseline {
			t.Fatalf("unexpected known-run change: %+v", refs)
		}
	case <-time.After(700 * time.Millisecond):
		t.Fatal("the unknown run prevented prompt observation of the known run")
	}
}

func TestRunWaitRefusalPauseSurvivesRotationToFanOut(t *testing.T) {
	runs := pagedRunsOf(heldFanOut*workbridgev1.MaxRunsPerWait + 1)
	open := &signalOpenRuns{runs: runs}
	calls := make(chan int, 32)
	wait := runWaitFunc(func(_ context.Context, _ []workbridgev1.RunToken, ms int) ([]workbridgev1.RunToken, error) {
		calls <- ms
		return nil, workbridge.ErrWaitUnsupported
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = runRunsWait(ctx, open, wait, nil, clock.NewSystem(), slog.New(slog.DiscardHandler)) }()
	select {
	case ms := <-calls:
		if ms != int(heldRotateHold.Milliseconds()) {
			t.Fatalf("first rotation wait = %d ms", ms)
		}
	case <-time.After(time.Second):
		t.Fatal("the rotation did not start")
	}
	refused := time.Now()
	open.set(runs[1:])
	select {
	case ms := <-calls:
		if gap := time.Since(refused); gap < heldProbePause-100*time.Millisecond || ms != int(heldHold.Milliseconds()) {
			t.Fatalf("refresh resumed with a request of %d ms after %v, want the full pause and a fan-out probe", ms, gap)
		}
	case <-time.After(heldProbePause + 3*time.Second):
		t.Fatal("refusal was never re-probed after the switch to fan-out")
	}
}

type partlySeededRuns struct {
	*worksqlite.Store
	seed []worksqlite.OpenRun
}

// OpenRuns appends immutable fixture runs after the real attempt, whose lifecycle is managed by SQLite.
func (r partlySeededRuns) OpenRuns(ctx context.Context, after string, limit int) ([]worksqlite.OpenRun, error) {
	runs, err := r.Store.OpenRuns(ctx, after, limit)
	if err != nil {
		return nil, err
	}
	for _, run := range r.seed {
		if len(runs) == limit {
			break
		}
		if run.ExecutionRequestID > after {
			runs = append(runs, run)
		}
	}
	return runs, nil
}

func TestRotationReachesTailDuringRunIDWrites(t *testing.T) {
	store := openHeldStore(t)
	exec := addWatchedAttempt(t, store, "work-1")
	if err := store.RecordRunID(t.Context(), exec, "fresh-0"); err != nil {
		t.Fatal(err)
	}
	seed := pagedRunsOf(heldFanOut * workbridgev1.MaxRunsPerWait)
	for i := range seed {
		seed[i].ExecutionRequestID = "z-" + seed[i].ExecutionRequestID
	}
	pages := make(chan []workbridgev1.RunToken, 1)
	wait := runWaitFunc(func(ctx context.Context, runs []workbridgev1.RunToken, _ int) ([]workbridgev1.RunToken, error) {
		select {
		case pages <- runs:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	done := make(chan error, 1)
	go func() {
		done <- runRunsWait(ctx, partlySeededRuns{Store: store, seed: seed}, wait, nil, clock.NewSystem(), slog.New(slog.DiscardHandler))
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run watcher: %v", err)
		}
	}()
	tail := seed[len(seed)-1].RunID
	for i := 1; i <= heldFanOut+1; i++ {
		select {
		case page := <-pages:
			if slices.ContainsFunc(page, func(r workbridgev1.RunToken) bool { return r.RunID == tail }) {
				return
			}
			if err := store.RecordRunID(ctx, exec, fmt.Sprintf("fresh-%d", i)); err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("rotation stalled during RunID writes")
		}
	}
	t.Fatalf("rotation did not reach %s after %d pages", tail, heldFanOut+1)
}

func TestRotationReturnsToFanOutAfterSQLiteResult(t *testing.T) {
	store := openHeldStore(t)
	const workID = "work-1"
	exec := addWatchedAttempt(t, store, workID)
	if _, err := workruntime.NewDeliver(store, store, acceptingRegistrar{}, &heldStart{}, workruntime.NewRecordResult(store)).Execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordRunID(t.Context(), exec, "real-run"); err != nil {
		t.Fatal(err)
	}
	seed := pagedRunsOf(heldFanOut * workbridgev1.MaxRunsPerWait)
	for i := range seed {
		seed[i].ExecutionRequestID = "z-" + seed[i].ExecutionRequestID
	}
	rotating, parallel := make(chan struct{}, 1), make(chan struct{}, 1)
	wait := runWaitFunc(func(ctx context.Context, _ []workbridgev1.RunToken, ms int) ([]workbridgev1.RunToken, error) {
		c := rotating
		if ms == int(heldHold.Milliseconds()) {
			c = parallel
		}
		select {
		case c <- struct{}{}:
		default:
		}
		sleepCtx(ctx, 10*time.Millisecond)
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runRunsWait(ctx, partlySeededRuns{Store: store, seed: seed}, wait, nil, clock.NewSystem(), slog.New(slog.DiscardHandler))
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run watcher: %v", err)
		}
	})
	select {
	case <-rotating:
	case <-time.After(time.Second):
		t.Fatal("513 open runs did not rotate")
	}
	if _, err := workruntime.NewRecordResult(store).Execute(ctx, workruntime.ResultRequest{
		WorkID: workID,
		Report: workstate.ExecutionReport{ExecutionRequestID: exec, Status: workstate.ExecutionSucceeded, Result: "done"},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-parallel:
	case <-time.After(4 * time.Second):
		t.Fatal("closing a SQLite attempt did not restore parallel waits")
	}
}
