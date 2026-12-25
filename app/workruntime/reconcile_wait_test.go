package workruntime

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// wallClock is the system clock of the queue tests.
type wallClock struct{}

// Now returns the current time.
func (wallClock) Now() time.Time { return time.Now() }

// newTestQueue returns an empty queue.
func newTestQueue() *dispatchQueue {
	return newDispatchQueue(dispatchDefaultSafetyDeferral)
}

// silent is the logger of the queue tests.
var silent = slog.New(slog.DiscardHandler)

// TestQueueKeepsOneFastWorkerPerWork checks that one assignment owns the work until all its point observations have finished.
func TestQueueKeepsOneFastWorkerPerWork(t *testing.T) {
	q, now := newTestQueue(), time.Unix(1000, 0)
	q.merge(pointSignals([]AttemptRef{{WorkID: "w1", ExecutionRequestID: "e1"}, {WorkID: "w1", ExecutionRequestID: "e2"}}), now)
	jobs := q.start(now)
	if len(jobs) != 1 || len(jobs[0]) != 2 || jobs[0][0].execID != "e1" || jobs[0][1].execID != "e2" {
		t.Fatalf("first jobs = %+v, want e1 and e2 in one assignment", jobs)
	}
	q.merge(pointSignals([]AttemptRef{{WorkID: "w1", ExecutionRequestID: "e3"}}), now)
	if next := q.start(now); len(next) != 0 {
		t.Fatalf("jobs while the batch is in flight = %+v", next)
	}
	if err := q.finish([]dispatchDone{
		{workID: "w1", execID: "e1", obs: jobs[0][0].obs, outcome: dispatchSettled},
		{workID: "w1", execID: "e2", obs: jobs[0][1].obs, outcome: dispatchSettled},
	}, now, silent); err != nil {
		t.Fatal(err)
	}
	if jobs = q.start(now); len(jobs) != 1 || len(jobs[0]) != 1 || jobs[0][0].execID != "e3" || q.fast != 1 {
		t.Fatalf("second jobs = %+v with %d fast slots, want only e3", jobs, q.fast)
	}
}

func TestQueuePicksPointBeforeOlderSafetyOfTheSameWork(t *testing.T) {
	q, now := newTestQueue(), time.Unix(1000, 0)
	q.merge(pointSignals([]AttemptRef{
		{WorkID: "work", ExecutionRequestID: "first-safety", Baseline: true},
		{WorkID: "work", ExecutionRequestID: "next-safety", Baseline: true},
	}), now)
	jobs := q.start(now)
	if len(jobs) != 1 || len(jobs[0]) != 1 || jobs[0][0].execID != "first-safety" || jobs[0][0].point {
		t.Fatalf("initial assignment = %+v, want the first safety candidate", jobs)
	}
	now = now.Add(dispatchFastDeadline)
	q.merge(pointSignals([]AttemptRef{
		{WorkID: "work", ExecutionRequestID: "first-point"},
		{WorkID: "work", ExecutionRequestID: "next-point"},
	}), now)
	finishOrFail(t, q, dispatchDone{workID: "work", execID: jobs[0][0].execID, obs: jobs[0][0].obs, outcome: dispatchTimedOut}, now)
	jobs = q.start(now)
	if len(jobs) != 1 || len(jobs[0]) != 2 || jobs[0][0].execID != "first-point" || jobs[0][1].execID != "next-point" {
		t.Fatalf("next assignment = %+v, want both points in order", jobs)
	}
	if err := q.finish([]dispatchDone{
		{workID: "work", execID: "first-point", obs: jobs[0][0].obs, outcome: dispatchTimedOut},
		{workID: "work", execID: "next-point", obs: jobs[0][1].obs, outcome: dispatchSettled},
	}, now, silent); err != nil {
		t.Fatal(err)
	}
	if jobs := q.start(now); len(jobs) != 0 {
		t.Fatalf("safety started while the point awaited retry: %+v", jobs)
	}
	now = now.Add(dispatchFastBackoff)
	jobs = q.start(now)
	if len(jobs) != 1 || len(jobs[0]) != 1 || jobs[0][0].execID != "first-point" {
		t.Fatalf("retry assignment = %+v, want the timed-out point alone", jobs)
	}
	finishOrFail(t, q, dispatchDone{workID: "work", execID: "first-point", obs: jobs[0][0].obs, outcome: dispatchSettled}, now)
	now = now.Add(dispatchPointQuiet)
	for _, want := range []string{"first-safety", "next-safety"} {
		jobs := q.start(now)
		if len(jobs) != 1 || len(jobs[0]) != 1 || jobs[0][0].execID != want {
			t.Fatalf("safety assignment = %+v, want %s alone", jobs, want)
		}
		finishOrFail(t, q, dispatchDone{workID: "work", execID: want, obs: jobs[0][0].obs, outcome: dispatchSettled}, now)
	}
}

func TestQueueDefersSafetyOnlyForWorkWithRecentPoints(t *testing.T) {
	q, start := newTestQueue(), time.Unix(1000, 0)
	q.merge(pointSignals([]AttemptRef{
		{WorkID: "busy", ExecutionRequestID: "busy-safety", Baseline: true},
		{WorkID: "idle", ExecutionRequestID: "idle-safety", Baseline: true},
		{WorkID: "busy", ExecutionRequestID: "first-point"},
	}), start)
	jobs := q.start(start)
	if len(jobs) != 2 || jobs[0][0].execID != "first-point" || jobs[1][0].execID != "idle-safety" {
		t.Fatalf("initial jobs = %+v, want the point and the other work's safety", jobs)
	}
	finishOrFail(t, q, dispatchDone{workID: "idle", execID: "idle-safety", obs: jobs[1][0].obs, outcome: dispatchSettled}, start)
	finishOrFail(t, q, dispatchDone{workID: "busy", execID: "first-point", obs: jobs[0][0].obs, outcome: dispatchSettled}, start.Add(200*time.Millisecond))

	now := start.Add(250 * time.Millisecond)
	if jobs := q.start(now); len(jobs) != 0 {
		t.Fatalf("safety filled the gap between point batches: %+v", jobs)
	}
	if wake, ok := q.nextReady(now); !ok || !wake.Equal(start.Add(dispatchPointQuiet)) {
		t.Fatalf("next wake = %v, %v, want the end of the quiet window", wake, ok)
	}

	now = start.Add(251 * time.Millisecond)
	q.merge(pointSignals([]AttemptRef{{WorkID: "busy", ExecutionRequestID: "next-point"}}), now)
	jobs = q.start(now)
	if len(jobs) != 1 || jobs[0][0].execID != "next-point" {
		t.Fatalf("next point must start before the safety timer: %+v", jobs)
	}
	finishOrFail(t, q, dispatchDone{workID: "busy", execID: "next-point", obs: jobs[0][0].obs, outcome: dispatchSettled}, now)
	if jobs := q.start(start.Add(dispatchPointQuiet)); len(jobs) != 0 {
		t.Fatalf("old timer admitted safety after a new point: %+v", jobs)
	}
	now = now.Add(dispatchPointQuiet)
	if jobs := q.start(now); len(jobs) != 1 || jobs[0][0].execID != "busy-safety" {
		t.Fatalf("safety after the last quiet window = %+v", jobs)
	}
}

func TestQueueAdmitsOneSafetyAssignmentAtDeferralLimit(t *testing.T) {
	const limit = 750 * time.Millisecond
	q, start := newDispatchQueue(limit), time.Unix(1000, 0)
	q.merge(pointSignals([]AttemptRef{
		{WorkID: "work", ExecutionRequestID: "first-safety", Baseline: true},
		{WorkID: "work", ExecutionRequestID: "second-safety", Baseline: true},
	}), start)
	for _, at := range []time.Time{start, start.Add(250 * time.Millisecond), start.Add(500 * time.Millisecond)} {
		q.merge(pointSignals([]AttemptRef{{WorkID: "work", ExecutionRequestID: "point"}}), at)
		jobs := q.start(at)
		if len(jobs) != 1 || jobs[0][0].execID != "point" {
			t.Fatalf("jobs while point traffic continues = %+v, want one point", jobs)
		}
		finishOrFail(t, q, dispatchDone{workID: "work", execID: "point", obs: jobs[0][0].obs, outcome: dispatchSettled}, at)
		if jobs := q.start(at); len(jobs) != 0 {
			t.Fatalf("jobs before the deferral limit = %+v", jobs)
		}
	}
	if wake, ok := q.nextReady(start.Add(500 * time.Millisecond)); !ok || !wake.Equal(start.Add(limit)) {
		t.Fatalf("next wake = %v, %v, want the deferral limit", wake, ok)
	}
	now := start.Add(limit)
	jobs := q.start(now)
	if len(jobs) != 1 || len(jobs[0]) != 1 || jobs[0][0].execID != "first-safety" {
		t.Fatalf("jobs at the deferral limit = %+v, want only the first safety candidate", jobs)
	}
	finishOrFail(t, q, dispatchDone{workID: "work", execID: "first-safety", obs: jobs[0][0].obs, outcome: dispatchSettled}, now)
	if jobs := q.start(now); len(jobs) != 0 {
		t.Fatalf("the second safety candidate bypassed the quiet window: %+v", jobs)
	}
}

func TestQueueSafetyCapAppliesWhenPointKeepsFailing(t *testing.T) {
	const limit = 750 * time.Millisecond
	q, now := newDispatchQueue(limit), time.Unix(1000, 0)
	q.merge(pointSignals([]AttemptRef{
		{WorkID: "work", ExecutionRequestID: "cancel", Baseline: true},
		{WorkID: "work", ExecutionRequestID: "point"},
	}), now)
	for _, elapsed := range []time.Duration{0, 250 * time.Millisecond, 500 * time.Millisecond} {
		at := now.Add(elapsed)
		q.merge(pointSignals([]AttemptRef{{WorkID: "work", ExecutionRequestID: "point"}}), at)
		jobs := q.start(at)
		if len(jobs) != 1 || jobs[0][0].execID != "point" {
			t.Fatalf("initial jobs = %+v, want the point", jobs)
		}
		finishOrFail(t, q, dispatchDone{workID: "work", execID: "point", obs: jobs[0][0].obs, outcome: dispatchFailed}, at)
		if jobs := q.start(at); len(jobs) != 0 {
			t.Fatalf("safety ran during point backoff before the cap: %+v", jobs)
		}
	}
	jobs := q.start(now.Add(limit))
	if len(jobs) != 1 || jobs[0][0].execID != "cancel" {
		t.Fatalf("jobs at cap with point in backoff = %+v, want cancel", jobs)
	}
}

func TestSafetySeesCoreOnlyResultForCoveredRun(t *testing.T) {
	r := newRig()
	ID := startRunning(t, r)
	r.exec.known[ID] = workstate.ExecutionReport{ExecutionRequestID: ID, Status: workstate.ExecutionSucceeded, Result: "core-only result"}
	d := NewDispatch(NewReconcile(r.st, r.box, r.exec, r.results), wallClock{}, silent).
		WithRunCoverage(func(AttemptRef) bool { return true })
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- d.Safety(ctx, []string{testWorkID}) }()
	q, now := newTestQueue(), time.Now()
	select {
	case sig := <-d.in:
		q.merge(sig, now)
	case err := <-done:
		t.Fatalf("covered attempt was omitted from periodic safety: %v", err)
	case <-ctx.Done():
		t.Fatal("safety pass did not reach the queue")
	}
	for _, batch := range q.start(now) {
		if err := q.finish(d.work(ctx, batch), now, silent); err != nil {
			t.Fatal(err)
		}
	}
	st, err := r.st.Load(ctx, testWorkID)
	if err != nil || st.Attempts[0].Outcome != work.OutcomeSubmitted {
		t.Fatalf("covered attempt missed the Core-only result: %+v, %v", st.Attempts, err)
	}
}

func TestSafetyPromotesStopsAlreadyInTheWideQueue(t *testing.T) {
	r := newRig()
	state := work.State{Work: testWork()}
	for i := range 512 {
		id := fmt.Sprintf("attempt-%03d", i)
		state.Items = append(state.Items, work.Item{ID: id, State: work.ItemRunning, Generation: 1})
		state.Attempts = append(state.Attempts, work.Attempt{ItemID: id, ExecutionRequestID: id, Generation: 1})
	}
	const first, last = "attempt-000", "attempt-511"
	r.st.states[testWorkID] = state
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionRunning, workstate.ExecutionRunning}
	d := NewDispatch(NewReconcile(r.st, r.box, r.exec, r.results), wallClock{}, silent)
	q, now := newTestQueue(), time.Unix(1000, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	refresh := func() {
		done := make(chan error, 1)
		go func() { done <- d.Safety(ctx, []string{testWorkID}) }()
		select {
		case sig := <-d.in:
			q.merge(sig, now)
		case <-ctx.Done():
			t.Fatal("safety pass did not reach the queue")
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	take := func(want string) dispatchBatch {
		jobs := q.start(now)
		if len(jobs) != 1 || len(jobs[0]) != 1 || jobs[0][0].execID != want {
			t.Fatalf("next assignment = %+v, want %s", jobs, want)
		}
		return jobs[0]
	}
	refresh()
	old := take(first)[0]
	state.Items[0].State = work.ItemStopping
	state.Items[len(state.Items)-1].State = work.ItemStopping
	refresh()
	q.merge(pointSignals([]AttemptRef{{WorkID: testWorkID, ExecutionRequestID: "point"}}), now)
	finishOrFail(t, q, dispatchDone{workID: testWorkID, execID: first, obs: old.obs, outcome: dispatchSettled}, now)
	point := take("point")[0]
	finishOrFail(t, q, dispatchDone{workID: testWorkID, execID: point.execID, obs: point.obs, outcome: dispatchSettled}, now)
	if got := q.start(now.Add(dispatchPointQuiet - time.Millisecond)); len(got) != 0 {
		t.Fatalf("a cancel bypassed the point quiet window: %+v", got)
	}
	now = now.Add(dispatchPointQuiet)
	for _, id := range []string{first, last} {
		if err := q.finish(d.work(ctx, take(id)), now, silent); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.exec.cancelled; len(got) != 2 || got[0] != first || got[1] != last {
		t.Fatalf("executor cancels = %v, want %s and %s", got, first, last)
	}
	take("attempt-001")
}

func TestOldRunReportKeepsTheReplacementBaseline(t *testing.T) {
	r := newRig()
	id := startRunning(t, r)
	q, now := newTestQueue(), time.Now()
	old := AttemptRef{WorkID: testWorkID, ExecutionRequestID: id, RunID: "old"}
	newRun := AttemptRef{WorkID: testWorkID, ExecutionRequestID: id, RunID: "new", Baseline: true}
	q.merge(pointSignals([]AttemptRef{old}), now)
	first := q.start(now)[0]
	exec := &queueExec{hook: func(context.Context, int) (workstate.ExecutionReport, error) {
		q.merge(pointSignals([]AttemptRef{newRun}), now)
		return workstate.ExecutionReport{ExecutionRequestID: id, RunID: "old", Status: workstate.ExecutionSucceeded, Result: "stale"}, nil
	}}
	d := NewDispatch(NewReconcile(r.st, r.box, exec, r.results), wallClock{}, silent)
	if err := q.finish(d.work(t.Context(), first), now, silent); err != nil {
		t.Fatal(err)
	}
	st, err := r.st.Load(t.Context(), testWorkID)
	if err != nil || st.Attempts[0].Outcome != work.OutcomeOpen {
		t.Fatalf("old run closed the attempt: %+v, %v", st.Attempts, err)
	}
	next := q.start(now.Add(dispatchPointQuiet))
	if len(next) != 1 || next[0][0].runID != "new" || !next[0][0].baseline || next[0][0].point {
		t.Fatalf("replacement baseline = %+v", next)
	}
}

// TestQueueKeepsTheLastFastSlotForPointSignals checks design fix C: the safety pass fills at most dispatchSafetySlots fast slots, and a
// point signal always finds the last one free.
func TestQueueKeepsTheLastFastSlotForPointSignals(t *testing.T) {
	q, now := newTestQueue(), time.Unix(1000, 0)
	var safety []dispatchSignal
	for i := range dispatchFastSlots {
		safety = append(safety, dispatchSignal{ref: AttemptRef{WorkID: fmt.Sprintf("w%d", i), ExecutionRequestID: fmt.Sprintf("s%d", i)}})
	}
	q.merge(safety, now)
	if jobs := q.start(now); len(jobs) != dispatchSafetySlots {
		t.Fatalf("safety jobs = %d, want %d", len(jobs), dispatchSafetySlots)
	}
	q.merge(pointSignals([]AttemptRef{{WorkID: "wp", ExecutionRequestID: "p1"}}), now)
	jobs := q.start(now)
	if len(jobs) != 1 || jobs[0][0].execID != "p1" || q.fast != dispatchFastSlots {
		t.Fatalf("point jobs = %+v with %d fast, want p1 in the reserved slot", jobs, q.fast)
	}
}

// TestQueueOrdersWorksByTheirFirstSignal checks design fix C: the ready works are chosen by the age of their first signal.
func TestQueueOrdersWorksByTheirFirstSignal(t *testing.T) {
	q, t0 := newTestQueue(), time.Unix(100, 0)
	q.merge(pointSignals([]AttemptRef{{WorkID: "late", ExecutionRequestID: "l1"}}), t0.Add(time.Second))
	q.merge(pointSignals([]AttemptRef{{WorkID: "early", ExecutionRequestID: "e1"}, {WorkID: "early", ExecutionRequestID: "e2"}}), t0)
	jobs := q.start(t0.Add(2 * time.Second))
	if len(jobs) != 2 || jobs[0][0].execID != "e1" || jobs[1][0].execID != "l1" {
		t.Fatalf("jobs = %+v, want e1 of the early work, then l1", jobs)
	}
}

// TestQueueLateSignalSurvivesAnOldAnswer checks design fix C: an answer to an older observation does not clear a newer signal of the
// same attempt, which is asked again at once.
func TestQueueLateSignalSurvivesAnOldAnswer(t *testing.T) {
	q, now := newTestQueue(), time.Unix(1000, 0)
	q.merge(pointSignals([]AttemptRef{{WorkID: "w1", ExecutionRequestID: "e1"}}), now)
	first := q.start(now)
	q.merge(pointSignals([]AttemptRef{{WorkID: "w1", ExecutionRequestID: "e1"}}), now)
	if err := q.finish([]dispatchDone{{workID: "w1", execID: "e1", obs: first[0][0].obs, outcome: dispatchSettled}}, now, silent); err != nil {
		t.Fatal(err)
	}
	second := q.start(now)
	if len(second) != 1 || second[0][0].obs == first[0][0].obs {
		t.Fatalf("after the old answer the newer signal waits: jobs %+v", second)
	}
	if err := q.finish([]dispatchDone{{workID: "w1", execID: "e1", obs: second[0][0].obs, outcome: dispatchSettled}}, now, silent); err != nil {
		t.Fatal(err)
	}
	if len(q.entries) != 0 {
		t.Fatalf("settled record stays: %+v", q.entries)
	}
}

// TestQueueSafetyDoesNotDuplicateAPendingRecord checks design fix C: both sources converge in the one pending record of an attempt.
func TestQueueSafetyDoesNotDuplicateAPendingRecord(t *testing.T) {
	q, now := newTestQueue(), time.Unix(1000, 0)
	q.merge(pointSignals([]AttemptRef{{WorkID: "w1", ExecutionRequestID: "e1"}}), now)
	obs := q.entries["e1"].obs
	q.merge([]dispatchSignal{{ref: AttemptRef{WorkID: "w1", ExecutionRequestID: "e1"}}}, now)
	if len(q.entries) != 1 || q.entries["e1"].obs != obs || !q.entries["e1"].point {
		t.Fatalf("safety changed the point record: %+v", q.entries["e1"])
	}
}

// TestQueueMovesTwoTimeoutsToTheLongQueue checks design fix C: two timeouts in a row of one attempt move it to the long queue, which
// holds one call at a time and does not hold the work slot.
func TestQueueMovesTwoTimeoutsToTheLongQueue(t *testing.T) {
	q, now := newTestQueue(), time.Unix(1000, 0)
	q.merge(pointSignals([]AttemptRef{{WorkID: "w1", ExecutionRequestID: "e1"}}), now)
	job := q.start(now)[0][0]
	if err := q.finish([]dispatchDone{{workID: "w1", execID: "e1", obs: job.obs, outcome: dispatchTimedOut}}, now, silent); err != nil {
		t.Fatal(err)
	}
	if q.entries["e1"].long || q.entries["e1"].timeouts != 1 {
		t.Fatalf("after one timeout: %+v, want a fast retry", q.entries["e1"])
	}
	later := now.Add(dispatchFastBackoff)
	job = q.start(later)[0][0]
	if err := q.finish([]dispatchDone{{workID: "w1", execID: "e1", obs: job.obs, outcome: dispatchTimedOut}}, later, silent); err != nil {
		t.Fatal(err)
	}
	if !q.entries["e1"].long {
		t.Fatalf("after two timeouts: %+v, want the long queue", q.entries["e1"])
	}
	long := q.start(later)
	if len(long) != 1 || !long[0][0].long || q.fast != 0 || q.busy["w1"] {
		t.Fatalf("long job = %+v with fast %d; the long call must not hold a fast slot or the work", long, q.fast)
	}
	q.merge(pointSignals([]AttemptRef{{WorkID: "w1", ExecutionRequestID: "e2"}}), later)
	if extra := q.start(later); len(extra) != 1 || extra[0][0].long || extra[0][0].execID != "e2" {
		t.Fatalf("while the long call runs, fast jobs go on: %+v", extra)
	}
}

// TestQueueSuccessResetsTheTimeouts checks design fix C: an answer resets the timeouts in a row of the attempt.
func TestQueueSuccessResetsTheTimeouts(t *testing.T) {
	q, now := newTestQueue(), time.Unix(1000, 0)
	q.merge(pointSignals([]AttemptRef{{WorkID: "w1", ExecutionRequestID: "e1"}}), now)
	job := q.start(now)[0][0]
	if err := q.finish([]dispatchDone{{workID: "w1", execID: "e1", obs: job.obs, outcome: dispatchTimedOut}}, now, silent); err != nil {
		t.Fatal(err)
	}
	later := now.Add(dispatchFastBackoff)
	q.merge(pointSignals([]AttemptRef{{WorkID: "w1", ExecutionRequestID: "e1"}}), later)
	job = q.start(later)[0][0]
	if err := q.finish([]dispatchDone{{workID: "w1", execID: "e1", obs: job.obs - 1, outcome: dispatchSettled}}, later, silent); err != nil {
		t.Fatal(err)
	}
	if e := q.entries["e1"]; e == nil || e.timeouts != 0 || e.long {
		t.Fatalf("record after an answer = %+v, want no timeouts in a row", e)
	}
}

// TestQueueWaitsForTheExecuteAck checks design fix C: an attempt whose execute request is not acknowledged yet is looked at again after
// its short backoff, and not at once.
func TestQueueWaitsForTheExecuteAck(t *testing.T) {
	q, now := newTestQueue(), time.Unix(1000, 0)
	q.merge(pointSignals([]AttemptRef{{WorkID: "w1", ExecutionRequestID: "e1"}}), now)
	job := q.start(now)[0][0]
	if err := q.finish([]dispatchDone{{workID: "w1", execID: "e1", obs: job.obs, outcome: dispatchWaitAck}}, now, silent); err != nil {
		t.Fatal(err)
	}
	if jobs := q.start(now); len(jobs) != 0 {
		t.Fatalf("an unacknowledged attempt was asked at once: %+v", jobs)
	}
	if next, ok := q.nextReady(now); !ok || next.Sub(now) != dispatchAckBackoff {
		t.Fatalf("next wake = %v, %v; want the ack backoff", next.Sub(now), ok)
	}
	if jobs := q.start(now.Add(dispatchAckBackoff)); len(jobs) != 1 {
		t.Fatalf("after the backoff jobs = %+v, want one", jobs)
	}
}

type dispatchReadStore struct {
	workstate.Store
	state work.State
	loads int
}

// Load returns the snapshot shared by the observations in a point batch.
func (s *dispatchReadStore) Load(context.Context, string) (work.State, error) {
	s.loads++
	return s.state, nil
}

func TestDispatchReadsWorkOnceForReadyPoints(t *testing.T) {
	ids := []string{"first", "second"}
	store := &dispatchReadStore{state: work.State{Attempts: []work.Attempt{
		{ExecutionRequestID: ids[0], Outcome: work.OutcomeOpen},
		{ExecutionRequestID: ids[1], Outcome: work.OutcomeOpen},
	}}}
	exec := &queueExec{hook: func(ctx context.Context, n int) (workstate.ExecutionReport, error) {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > dispatchFastDeadline {
			t.Errorf("call %d has deadline %v, want the fast deadline", n, deadline)
		}
		return workstate.ExecutionReport{ExecutionRequestID: ids[n-1], Status: workstate.ExecutionRunning}, nil
	}}
	dispatch := NewDispatch(NewReconcile(store, &memOutbox{}, exec, NewRecordResult(store)), wallClock{}, silent)
	queue := newTestQueue()
	now := time.Now()
	queue.merge(pointSignals([]AttemptRef{
		{WorkID: testWorkID, ExecutionRequestID: ids[0]},
		{WorkID: testWorkID, ExecutionRequestID: ids[1]},
	}), now)
	batches := queue.start(now)
	if len(batches) != 1 {
		t.Fatalf("assignments = %+v, want one work batch", batches)
	}
	results := dispatch.work(t.Context(), batches[0])
	if store.loads != 1 || exec.count() != 2 || len(results) != 2 {
		t.Fatalf("snapshot reads = %d, status calls = %d, results = %+v", store.loads, exec.count(), results)
	}
	for i, result := range results {
		if result.execID != ids[i] || result.outcome != dispatchSettled || result.err != nil {
			t.Fatalf("result %d = %+v, want a settled observation of %s", i, result, ids[i])
		}
	}
}

type batchWriteProbe struct {
	dispatchReadStore
	firstWrite chan struct{}
	secondCall chan struct{}
	commands   []string
}

// Apply keeps the first result transaction open until the second status call has started.
func (s *batchWriteProbe) Apply(ctx context.Context, _, commandID, _ string, _ workstate.Transition) (workstate.Receipt, work.State, error) {
	s.commands = append(s.commands, commandID)
	if len(s.commands) == 1 {
		close(s.firstWrite)
		select {
		case <-s.secondCall:
		case <-ctx.Done():
			return workstate.Receipt{}, work.State{}, ctx.Err()
		}
	}
	return workstate.Receipt{Applied: true}, s.state, nil
}

func TestDispatchOverlapsFirstWriteWithSecondStatusInOneAssignment(t *testing.T) {
	snapshot := dispatchReadStore{state: work.State{Attempts: []work.Attempt{
		{ExecutionRequestID: "first", Outcome: work.OutcomeOpen},
		{ExecutionRequestID: "second", Outcome: work.OutcomeOpen},
	}}}
	store := &batchWriteProbe{
		dispatchReadStore: snapshot,
		firstWrite:        make(chan struct{}),
		secondCall:        make(chan struct{}),
	}
	exec := &queueExec{hook: func(ctx context.Context, n int) (workstate.ExecutionReport, error) {
		id := "first"
		if n == 2 {
			id = "second"
			select {
			case <-store.firstWrite:
			case <-ctx.Done():
				return workstate.ExecutionReport{}, ctx.Err()
			}
			close(store.secondCall)
		}
		return workstate.ExecutionReport{ExecutionRequestID: id, Status: workstate.ExecutionSucceeded, Result: "done"}, nil
	}}
	d := NewDispatch(NewReconcile(store, &memOutbox{}, exec, NewRecordResult(store)), wallClock{}, silent)
	timings := make(chan DispatchTiming, 1)
	d.WithTiming(func(timing DispatchTiming) { timings <- timing })
	points := make(chan AttemptPoints, 1)
	points <- AttemptPoints{Refs: []AttemptRef{{WorkID: testWorkID, ExecutionRequestID: "first"}, {WorkID: testWorkID, ExecutionRequestID: "second"}}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx, points) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("dispatcher: %v", err)
		}
	}()
	select {
	case timing := <-timings:
		if store.loads != 1 || timing.WorkReads != 1 || timing.NetworkCalls != 2 || len(timing.Results) != 2 {
			t.Fatalf("expected one read and two calls in one assignment: loads=%d, timing=%+v", store.loads, timing)
		}
		if len(store.commands) != 2 || store.commands[0] != "result:first:succeeded" || store.commands[1] != "result:second:succeeded" {
			t.Fatalf("writes did not commit in order: %v", store.commands)
		}
	case <-ctx.Done():
		t.Fatal("the second status did not start while the first write was open")
	}
}

func TestDispatchTimingReportsCommitBeforeSlotRelease(t *testing.T) {
	r := newRig()
	id := startRunning(t, r)
	r.exec.known[id] = workstate.ExecutionReport{ExecutionRequestID: id, Status: workstate.ExecutionSucceeded, Result: "done"}
	timings := make(chan DispatchTiming, 1)
	d := NewDispatch(NewReconcile(r.st, r.box, r.exec, r.results), wallClock{}, silent).
		WithTiming(func(timing DispatchTiming) { timings <- timing })
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	points := make(chan AttemptPoints, 1)
	points <- AttemptPoints{Refs: []AttemptRef{{WorkID: testWorkID, ExecutionRequestID: id}}}
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx, points) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("dispatcher: %v", err)
		}
	}()
	select {
	case timing := <-timings:
		if !timing.Point || len(timing.Results) != 1 || timing.Results[0].ExecutionRequestID != id {
			t.Fatalf("unexpected timing: %+v", timing)
		}
		if applied := timing.Results[0].AppliedAt; applied.Before(timing.AssignedAt) || timing.ReleasedAt.Before(applied) {
			t.Fatalf("result time %v falls outside assignment %+v", applied, timing)
		}
	case <-ctx.Done():
		t.Fatal("dispatcher did not report the assignment")
	}
}

// TestDispatchServesABurstOfBatchesWithinTheBound checks design fix C: a series of batches of four point signals, two per work, every
// 251 ms over two works, is answered each within a second while every call takes 100 ms; one worker per work runs at a time and at most
// four fast calls are in flight. The network is simulated; the store path is covered by the deadline test. Short runs use 8 batches.
func TestDispatchServesABurstOfBatchesWithinTheBound(t *testing.T) {
	batches := 40
	if testing.Short() {
		batches = 8
	}
	var mu sync.Mutex
	inflight := map[string]int{}
	fast, maxFast := 0, 0
	finished := map[string]time.Time{}
	d := NewDispatch(nil, wallClock{}, silent)
	d.attempt = func(ctx context.Context, batch dispatchBatch) []dispatchDone {
		workID := batch[0].workID
		mu.Lock()
		inflight[workID]++
		if inflight[workID] > 1 {
			t.Errorf("two workers of work %s run at once", workID)
		}
		fast++
		maxFast = max(maxFast, fast)
		mu.Unlock()
		results := make([]dispatchDone, 0, len(batch))
		for _, job := range batch {
			select {
			case <-time.After(100 * time.Millisecond):
			case <-ctx.Done():
			}
			mu.Lock()
			finished[job.execID] = time.Now()
			mu.Unlock()
			results = append(results, dispatchDone{workID: workID, execID: job.execID, obs: job.obs, outcome: dispatchSettled})
		}
		mu.Lock()
		inflight[workID]--
		fast--
		mu.Unlock()
		return results
	}
	points := make(chan AttemptPoints)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- d.Run(ctx, points) }()
	signalled := make(map[string]time.Time)
	for b := range batches {
		batch := []AttemptRef{
			{WorkID: "w-a", ExecutionRequestID: fmt.Sprintf("a-%d-0", b)},
			{WorkID: "w-a", ExecutionRequestID: fmt.Sprintf("a-%d-1", b)},
			{WorkID: "w-b", ExecutionRequestID: fmt.Sprintf("b-%d-0", b)},
			{WorkID: "w-b", ExecutionRequestID: fmt.Sprintf("b-%d-1", b)},
		}
		now := time.Now()
		for _, r := range batch {
			signalled[r.ExecutionRequestID] = now
		}
		select {
		case points <- AttemptPoints{Refs: batch}:
		case <-ctx.Done():
			t.Fatal("the queue stopped during the burst")
		}
		time.Sleep(251 * time.Millisecond)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		n := len(finished)
		mu.Unlock()
		if n == 4*batches || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-runDone; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(finished) != 4*batches {
		t.Fatalf("answered %d of %d signals", len(finished), 4*batches)
	}
	var worst time.Duration
	for id, at := range finished {
		worst = max(worst, at.Sub(signalled[id]))
	}
	if worst > time.Second {
		t.Fatalf("the slowest answer took %v, want at most 1s", worst)
	}
	if maxFast > dispatchFastSlots {
		t.Fatalf("%d fast calls in flight, want at most %d", maxFast, dispatchFastSlots)
	}
}

// queueExec is the executor of the deadline test: every call goes to hook with its number, and the calls are counted with their
// deadlines.
type queueExec struct {
	mu        sync.Mutex
	deadlines []bool
	hook      func(ctx context.Context, n int) (workstate.ExecutionReport, error)
}

// Start is not used by the queue.
func (e *queueExec) Start(context.Context, work.Outgoing) (workstate.ExecutionReport, error) {
	return workstate.ExecutionReport{}, fmt.Errorf("start is not used by the queue")
}

// Status answers through the hook, with the number of the call.
func (e *queueExec) Status(ctx context.Context, _ string) (workstate.ExecutionReport, error) {
	return e.call(ctx)
}

// Cancel answers through the hook, with the number of the call.
func (e *queueExec) Cancel(ctx context.Context, _ string) (workstate.ExecutionReport, error) {
	return e.call(ctx)
}

// call records the deadline of the call and answers it through the hook.
func (e *queueExec) call(ctx context.Context) (workstate.ExecutionReport, error) {
	_, hasDeadline := ctx.Deadline()
	e.mu.Lock()
	e.deadlines = append(e.deadlines, hasDeadline)
	n := len(e.deadlines)
	e.mu.Unlock()
	return e.hook(ctx, n)
}

// count returns the calls so far.
func (e *queueExec) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.deadlines)
}

// TestDispatchTimesOutFastAndAnswersFromTheLongQueue checks design fix C: a status call of the fast pool has the 120 ms deadline, two
// timeouts in a row move the attempt to the long call without a deadline of its own, which answers after 250 ms, and the answer
// settles the attempt with no further call.
func TestDispatchTimesOutFastAndAnswersFromTheLongQueue(t *testing.T) {
	r := newRig()
	execID := startRunning(t, r)
	exec := &queueExec{hook: func(ctx context.Context, n int) (workstate.ExecutionReport, error) {
		if n <= 2 {
			<-ctx.Done()
			return workstate.ExecutionReport{}, ctx.Err()
		}
		select {
		case <-time.After(250 * time.Millisecond):
		case <-ctx.Done():
			return workstate.ExecutionReport{}, ctx.Err()
		}
		return workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionSucceeded, Result: "answered on the long path"}, nil
	}}
	d := NewDispatch(NewReconcile(r.st, r.box, exec, r.results), wallClock{}, silent)
	points := make(chan AttemptPoints, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- d.Run(ctx, points) }()
	points <- AttemptPoints{Refs: []AttemptRef{{WorkID: testWorkID, ExecutionRequestID: execID}}}
	deadline := time.Now().Add(5 * time.Second)
	for exec.count() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(600 * time.Millisecond)
	cancel()
	if err := <-runDone; err != nil {
		t.Fatal(err)
	}
	if got := exec.count(); got != 3 {
		t.Fatalf("calls = %d, want two fast timeouts and one long answer with no further call", got)
	}
	exec.mu.Lock()
	want := []bool{true, true, false}
	for i := range want {
		if exec.deadlines[i] != want[i] {
			t.Fatalf("deadlines = %v, want %v", exec.deadlines, want)
		}
	}
	exec.mu.Unlock()
	st, err := r.st.Load(t.Context(), testWorkID)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Attempts) != 1 || st.Attempts[0].Outcome == work.OutcomeOpen {
		t.Fatalf("attempt after the long answer = %+v, want it settled", st.Attempts)
	}
}
