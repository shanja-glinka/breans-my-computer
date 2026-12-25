package workruntime

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// finishOrFail applies one answer to the queue and fails the test on a store failure.
func finishOrFail(t *testing.T, q *dispatchQueue, r dispatchDone, now time.Time) {
	t.Helper()
	if err := q.finish([]dispatchDone{r}, now, silent); err != nil {
		t.Fatalf("finish: %v", err)
	}
}

// TestQueueOneCallPerExecutionRequestOnBothPaths checks design fix C on the queue itself: one pending record per execution request, so
// while its call runs neither a point signal nor a safety candidate starts a second call, on the fast path or on the long path. The
// next call starts only after the answer, and only for a signal that arrived during the call.
func TestQueueOneCallPerExecutionRequestOnBothPaths(t *testing.T) {
	q := newTestQueue()
	now := time.Now()
	ref := AttemptRef{WorkID: "w", ExecutionRequestID: "e"}
	calls := func(batches []dispatchBatch) (n int, long bool) {
		for _, batch := range batches {
			for _, j := range batch {
				if j.execID == "e" {
					n++
					long = j.long
				}
			}
		}
		return n, long
	}
	q.merge([]dispatchSignal{{ref: ref, point: true}}, now)
	first := q.start(now)
	if n, long := calls(first); n != 1 || long {
		t.Fatalf("first start: %d calls, long %v; want one fast call", n, long)
	}
	q.merge([]dispatchSignal{{ref: ref, point: true}, {ref: ref}}, now)
	if n, _ := calls(q.start(now)); n != 0 {
		t.Fatalf("a second call started while the first one runs: %d", n)
	}
	finishOrFail(t, q, dispatchDone{workID: "w", execID: "e", obs: first[0][0].obs, outcome: dispatchTimedOut}, now)
	second := q.start(now)
	if n, long := calls(second); n != 1 || long {
		t.Fatalf("after one timeout: %d calls, long %v; want the second fast call", n, long)
	}
	q.merge([]dispatchSignal{{ref: ref}}, now)
	finishOrFail(t, q, dispatchDone{workID: "w", execID: "e", obs: second[0][0].obs, outcome: dispatchTimedOut}, now)
	long := q.start(now)
	if n, isLong := calls(long); n != 1 || !isLong {
		t.Fatalf("after two timeouts: %d calls, long %v; want one long call", n, isLong)
	}
	q.merge([]dispatchSignal{{ref: ref, point: true}, {ref: ref}}, now)
	if n, _ := calls(q.start(now)); n != 0 {
		t.Fatalf("a call started while the long call runs: %d", n)
	}
	finishOrFail(t, q, dispatchDone{workID: "w", execID: "e", obs: long[0][0].obs, long: true, outcome: dispatchSettled}, now)
	after := q.start(now)
	if n, isLong := calls(after); n != 1 || isLong {
		t.Fatalf("after the settled long answer: %d calls, long %v; want one fast check for the signal of the call", n, isLong)
	}
	finishOrFail(t, q, dispatchDone{workID: "w", execID: "e", obs: after[0][0].obs, outcome: dispatchSettled}, now)
	if _, ok := q.entries["e"]; ok {
		t.Fatal("the record stayed after its last answer")
	}
}

// TestDispatchNeverRunsTwoCallsOfOneRequestAcrossThePaths checks design fix C with the running queue: while the long call of an attempt
// runs, a point signal and a safety pass for the same attempt start no second call of its execution request.
func TestDispatchNeverRunsTwoCallsOfOneRequestAcrossThePaths(t *testing.T) {
	r := newRig()
	execID := startRunning(t, r)
	var mu sync.Mutex
	inflight, maxInflight := 0, 0
	longStarted := make(chan struct{})
	release := make(chan struct{})
	extra := make(chan struct{}, 8)
	exec := &queueExec{hook: func(ctx context.Context, n int) (workstate.ExecutionReport, error) {
		mu.Lock()
		inflight++
		maxInflight = max(maxInflight, inflight)
		mu.Unlock()
		defer func() {
			mu.Lock()
			inflight--
			mu.Unlock()
		}()
		switch {
		case n <= dispatchTimeoutsToLong:
			<-ctx.Done()
			return workstate.ExecutionReport{}, ctx.Err()
		case n == dispatchTimeoutsToLong+1:
			close(longStarted)
			select {
			case <-release:
			case <-ctx.Done():
				return workstate.ExecutionReport{}, ctx.Err()
			}
			return workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionUnknownEffect, Reason: "stale long reply"}, nil
		default:
			select {
			case extra <- struct{}{}:
			default:
			}
			return workstate.ExecutionReport{ExecutionRequestID: execID, RunID: "current-run", Status: workstate.ExecutionSucceeded, Result: "done"}, nil
		}
	}}
	applied := make(chan struct{}, 1)
	d := NewDispatch(NewReconcile(r.st, r.box, exec, r.results), wallClock{}, silent).WithTiming(func(timing DispatchTiming) {
		for _, answer := range timing.Results {
			if !answer.AppliedAt.IsZero() {
				applied <- struct{}{}
			}
		}
	})
	points := make(chan AttemptPoints)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- d.Run(ctx, points) }()
	if err := d.Safety(ctx, []string{testWorkID}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-longStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("the long call did not start")
	}
	points <- AttemptPoints{Refs: []AttemptRef{{WorkID: testWorkID, ExecutionRequestID: execID, RunID: "current-run"}}}
	if err := d.Safety(ctx, []string{testWorkID}); err != nil {
		t.Fatalf("safety pass: %v", err)
	}
	select {
	case <-extra:
		t.Fatal("a second call of the request started while the long call runs")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	select {
	case <-extra:
	case <-time.After(time.Second):
		t.Fatal("the stale long answer prevented the newer point from being read")
	}
	select {
	case <-applied:
	case <-time.After(time.Second):
		t.Fatal("the newer result was not recorded")
	}
	cancel()
	if err := <-runDone; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	peak := maxInflight
	mu.Unlock()
	if peak != 1 {
		t.Fatalf("calls of the request in flight at once: %d, want 1", peak)
	}
	if got := exec.count(); got != dispatchTimeoutsToLong+2 {
		t.Fatalf("calls = %d, want two fast timeouts, one long answer and the point call", got)
	}
	st, err := r.st.Load(t.Context(), testWorkID)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Attempts) != 1 || st.Attempts[0].Outcome != work.OutcomeSubmitted || st.Attempts[0].Result == nil || st.Attempts[0].Result.Text != "done" {
		t.Fatalf("attempt after the newer point = %+v, want its fresh result", st.Attempts)
	}
}

type transitionBoundaryStore struct {
	workstate.Store
	beforeTransition func()
}

// Apply invokes the callback after the caller has reached the write transaction.
func (s transitionBoundaryStore) Apply(ctx context.Context, workID, commandID, fp string, fn workstate.Transition) (workstate.Receipt, work.State, error) {
	return s.Store.Apply(ctx, workID, commandID, fp, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		s.beforeTransition()
		return fn(st)
	})
}

func TestDispatchRechecksObservationInsideResultTransaction(t *testing.T) {
	r := newRig()
	id := startRunning(t, r)
	r.exec.known[id] = workstate.ExecutionReport{ExecutionRequestID: id, RunID: "old", Status: workstate.ExecutionSucceeded, Result: "stale"}
	q, now := newTestQueue(), time.Now()
	store := transitionBoundaryStore{Store: r.st, beforeTransition: func() {
		q.merge(pointSignals([]AttemptRef{{WorkID: testWorkID, ExecutionRequestID: id, RunID: "current"}}), now)
	}}
	d := NewDispatch(NewReconcile(store, r.box, r.exec, NewRecordResult(store)), wallClock{}, silent)
	q.merge(pointSignals([]AttemptRef{{WorkID: testWorkID, ExecutionRequestID: id, RunID: "old"}}), now)
	for _, batch := range q.start(now) {
		if err := q.finish(d.work(t.Context(), batch), now, silent); err != nil {
			t.Fatal(err)
		}
	}
	st, err := r.st.Load(t.Context(), testWorkID)
	if err != nil || st.Attempts[0].Outcome != work.OutcomeOpen || len(q.entries) != 1 {
		t.Fatalf("superseded result changed the work or retired pending work: %+v, %v, %v", st.Attempts, q.entries, err)
	}
}

func TestDispatchSafetyCompletesStopOutsideOpenRunView(t *testing.T) {
	r := newRig()
	id := startRunning(t, r)
	stopItemOne(t, r)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionUnknownEffect}
	if _, err := r.deliver.Execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	if attempt := r.attemptOf(t, id); attempt.Outcome != work.OutcomeUnknownEffect {
		t.Fatalf("expected the stopping attempt to be outside the open-runs view, got %s", attempt.Outcome)
	}
	exec := &queueExec{hook: func(context.Context, int) (workstate.ExecutionReport, error) {
		return workstate.ExecutionReport{ExecutionRequestID: id, RunID: "known-run", Status: workstate.ExecutionCancelled}, nil
	}}
	d := NewDispatch(NewReconcile(r.st, r.box, exec, r.results), wallClock{}, silent).
		WithCurrentRun(func(context.Context, AttemptRef) (bool, error) { return false, nil })
	q, now := newTestQueue(), time.Now()
	q.merge([]dispatchSignal{{ref: AttemptRef{WorkID: testWorkID, ExecutionRequestID: id}}}, now)
	for _, batch := range q.start(now) {
		if err := q.finish(d.work(t.Context(), batch), now, silent); err != nil {
			t.Fatal(err)
		}
	}
	if item := r.item(t, "item-1"); item.State != work.ItemStopped {
		t.Fatalf("safety left the item %s after its cancellation, want stopped", item.State)
	}
}

func TestDispatchPublishesAndFinishesOtherWorkDuringCommit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const a, b = "exec-a", "exec-b"
	aLocked, releaseA := make(chan struct{}), make(chan struct{})
	bStarted, finishB := make(chan struct{}), make(chan struct{})
	aNext := make(chan struct{})
	timings := make(chan DispatchTiming, 4)
	d := NewDispatch(nil, wallClock{}, silent).WithTiming(func(timing DispatchTiming) { timings <- timing })
	d.attempt = func(ctx context.Context, batch dispatchBatch) []dispatchDone {
		job := batch[0]
		switch job.runID {
		case "a-old":
			unlock := job.lockCurrent()
			if unlock == nil {
				return []dispatchDone{{err: errors.New("old observation lost its commit lock before the test could hold it")}}
			}
			close(aLocked)
			select {
			case <-releaseA:
			case <-ctx.Done():
			}
			unlock()
		case "a-new":
			close(aNext)
		case "b-old":
			close(bStarted)
			select {
			case <-finishB:
			case <-ctx.Done():
			}
		}
		return []dispatchDone{{workID: job.workID, execID: job.execID, runID: job.runID, obs: job.obs, outcome: dispatchSettled}}
	}
	points := make(chan AttemptPoints)
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx, points) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("dispatcher: %v", err)
		}
	}()
	send := func(workID, id, run string) <-chan struct{} {
		t.Helper()
		published := make(chan struct{})
		select {
		case points <- AttemptPoints{Refs: []AttemptRef{{WorkID: workID, ExecutionRequestID: id, RunID: run}}, Published: published}:
		case <-ctx.Done():
			t.Fatalf("dispatcher did not receive %s", run)
		}
		return published
	}
	await := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatalf("did not observe %s", what)
		}
	}
	send("work-b", b, "b-old")
	await(bStarted, "B's first assignment")
	send("work-a", a, "a-old")
	await(aLocked, "A's commit lock")
	aPublished := send("work-a", a, "a-new")
	await(send("work-b", b, "b-new"), "publication of B's new point during A's commit")
	close(finishB)
	select {
	case completed := <-timings:
		if len(completed.Results) != 1 || completed.Results[0].ExecutionRequestID != b {
			t.Fatalf("unexpected completion while A is committing: %+v", completed)
		}
	case <-ctx.Done():
		t.Fatal("dispatcher did not finish B during A's commit")
	}
	select {
	case <-aPublished:
		t.Fatal("A's new point was published while its old commit still held the lock")
	default:
	}
	close(releaseA)
	await(aPublished, "publication of A's new point after its commit")
	await(aNext, "A's new assignment")
}

// TestDispatchLongPathAnswersAtItsCallDelay checks design fix C: after two fast timeouts the attempt moves to the long call, which has no
// deadline of its own, and an answer after 150 ms or after 250 ms settles the attempt with no further call.
func TestDispatchLongPathAnswersAtItsCallDelay(t *testing.T) {
	for _, delay := range []time.Duration{150 * time.Millisecond, 250 * time.Millisecond} {
		t.Run(delay.String(), func(t *testing.T) {
			r := newRig()
			execID := startRunning(t, r)
			answered := make(chan struct{})
			exec := &queueExec{hook: func(ctx context.Context, n int) (workstate.ExecutionReport, error) {
				if n <= dispatchTimeoutsToLong {
					<-ctx.Done()
					return workstate.ExecutionReport{}, ctx.Err()
				}
				select {
				case <-time.After(delay):
				case <-ctx.Done():
					return workstate.ExecutionReport{}, ctx.Err()
				}
				close(answered)
				return workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionSucceeded, Result: "answered on the long path"}, nil
			}}
			d := NewDispatch(NewReconcile(r.st, r.box, exec, r.results), wallClock{}, silent)
			points := make(chan AttemptPoints, 1)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			runDone := make(chan error, 1)
			go func() { runDone <- d.Run(ctx, points) }()
			points <- AttemptPoints{Refs: []AttemptRef{{WorkID: testWorkID, ExecutionRequestID: execID}}}
			select {
			case <-answered:
			case <-time.After(5 * time.Second):
				t.Fatal("the long call did not answer")
			}
			<-time.After(100 * time.Millisecond)
			cancel()
			if err := <-runDone; err != nil {
				t.Fatal(err)
			}
			if got := exec.count(); got != dispatchTimeoutsToLong+1 {
				t.Fatalf("calls = %d, want two fast timeouts and one long answer with no further call", got)
			}
			exec.mu.Lock()
			deadlines := append([]bool(nil), exec.deadlines...)
			exec.mu.Unlock()
			for i, want := range []bool{true, true, false} {
				if deadlines[i] != want {
					t.Fatalf("deadlines = %v, want the two fast calls with a deadline and the long call without", deadlines)
				}
			}
			st, err := r.st.Load(t.Context(), testWorkID)
			if err != nil {
				t.Fatal(err)
			}
			if len(st.Attempts) != 1 || st.Attempts[0].Outcome == work.OutcomeOpen {
				t.Fatalf("attempt after the long answer = %+v, want it settled", st.Attempts)
			}
		})
	}
}
