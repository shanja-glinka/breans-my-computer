package workruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Reconcile is the periodic part of the recovery (IMPL-067 B3-01). It asks the executor about every open attempt
// that the executor has accepted, in each work it is given: the status of a running attempt, and a cancel of an
// attempt whose item is stopping, so that a stop is confirmed without waiting for another request of its work. A
// work that also holds an unacknowledged request is checked too. A call that fails is returned in Retry and asked
// again by the next pass; Reconcile starts nothing.
type Reconcile struct {
	store    workstate.Store
	outbox   workstate.Outbox
	executor workstate.Executor
	results  *RecordResult
}

// NewReconcile wires the scenario to the store, to the outbox that tells the accepted attempts, to the executor and
// to the result recorder.
func NewReconcile(store workstate.Store, outbox workstate.Outbox, executor workstate.Executor, results *RecordResult) *Reconcile {
	return &Reconcile{store: store, outbox: outbox, executor: executor, results: results}
}

// ReconcileResult counts one pass: the accepted open attempts it asked, the cancels it sent for stopping items,
// and the executor calls that failed and are asked again by the next pass.
type ReconcileResult struct {
	Checked   int
	Cancelled int
	Retry     []DeliveryFailure
}

// Execute asks the executor about the accepted open attempts of the works in workIDs and records each final answer.
// A failure of one work does not stop the others; their local errors are joined, and an executor failure is in
// ReconcileResult.Retry instead.
func (uc *Reconcile) Execute(ctx context.Context, workIDs []string) (ReconcileResult, error) {
	return uc.run(ctx, workIDs, nil)
}

// AttemptRef names one attempt of a work by its execution request.
type AttemptRef struct {
	// WorkID is the work of the attempt.
	WorkID string
	// ExecutionRequestID is the execution request of the attempt.
	ExecutionRequestID string
	// RunID is the run that produced the observation, if it came from the runs wait.
	RunID string
	// Baseline marks a first observation from the runs wait, which needs a safety read.
	Baseline bool
}

// AttemptPoints is one page's observations. The dispatcher closes Published after all refs have entered pending.
type AttemptPoints struct {
	Refs      []AttemptRef
	Published chan struct{}
}

// ExecuteAttempts asks the executor about the named attempts only (IMPL-083 phase 2, design D7): the attempts whose run Core reported as
// changed, so a change does not wait for the full pass of the reconciliation tick. The same rules as [Reconcile.Execute] apply to
// each attempt, and an attempt that is not open, or not accepted yet, is skipped.
func (uc *Reconcile) ExecuteAttempts(ctx context.Context, refs []AttemptRef) (ReconcileResult, error) {
	only := make(map[string]map[string]bool)
	var workIDs []string
	for _, r := range refs {
		if _, ok := only[r.WorkID]; !ok {
			only[r.WorkID] = make(map[string]bool)
			workIDs = append(workIDs, r.WorkID)
		}
		only[r.WorkID][r.ExecutionRequestID] = true
	}
	return uc.run(ctx, workIDs, only)
}

// run is the pass of [Reconcile.Execute] over workIDs; with only it asks about the named execution requests of each work.
func (uc *Reconcile) run(ctx context.Context, workIDs []string, only map[string]map[string]bool) (ReconcileResult, error) {
	pending, err := pendingExecutions(ctx, uc.outbox)
	if err != nil {
		return ReconcileResult{}, err
	}
	var tally reconcileTally
	var errs []error
	for _, workID := range workIDs {
		st, err := uc.store.Load(ctx, workID)
		if err != nil {
			errs = append(errs, fmt.Errorf("reconcile work %q: %w", workID, err))
			continue
		}
		if err := checkAcceptedOf(ctx, uc.executor, uc.results, workID, st, pending, &tally, only[workID]); err != nil {
			errs = append(errs, fmt.Errorf("reconcile work %q: %w", workID, err))
		}
	}
	return ReconcileResult{Checked: tally.checked, Cancelled: tally.cancelled, Retry: tally.retry}, errors.Join(errs...)
}

// reconcileTally counts what one pass over the works asked, the cancels it sent, and the executor calls that failed.
type reconcileTally struct {
	checked   int
	cancelled int
	retry     []DeliveryFailure
}

// pendingExecutions returns the execution requests of the execute requests that the outbox holds unacknowledged.
// An open attempt whose execute request is not in this set was acknowledged, so the executor has accepted it.
func pendingExecutions(ctx context.Context, outbox workstate.Outbox) (map[string]bool, error) {
	for limit := deliverBatch; ; limit *= 2 {
		batch, err := outbox.Pending(ctx, limit)
		if err != nil {
			return nil, fmt.Errorf("read outbox: %w", err)
		}
		if len(batch) < limit {
			pending := make(map[string]bool)
			for _, p := range batch {
				if p.Outgoing.Kind == work.OutgoingExecute {
					pending[p.Outgoing.ExecutionRequestID] = true
				}
			}
			return pending, nil
		}
	}
}

// checkAccepted asks the executor about every open attempt of st whose execute request is not pending, and about
// every attempt that reported an unknown effect while its item is stopping: a cancel when its item is stopping, a
// status otherwise. The answers are recorded. An executor failure is counted in tally.retry;
// only a failure to record an answer, which is a store failure, is returned.
func checkAccepted(ctx context.Context, executor workstate.Executor, results *RecordResult, workID string, st work.State, pending map[string]bool, tally *reconcileTally) error {
	return checkAcceptedOf(ctx, executor, results, workID, st, pending, tally, nil)
}

// checkAcceptedOf is [checkAccepted] over the attempts whose execution request is in only; a nil only means every attempt.
func checkAcceptedOf(ctx context.Context, executor workstate.Executor, results *RecordResult, workID string, st work.State, pending map[string]bool, tally *reconcileTally, only map[string]bool) error {
	for _, a := range st.Attempts {
		if only != nil && !only[a.ExecutionRequestID] {
			continue
		}
		stopping := attemptItemStopping(st, a.ExecutionRequestID)
		unknownStop := a.Outcome == work.OutcomeUnknownEffect && stopping
		if (a.Outcome != work.OutcomeOpen && !unknownStop) || pending[a.ExecutionRequestID] {
			continue
		}
		local, err := isLocalAssistantAttempt(ctx, results.store, workID, a.ExecutionRequestID)
		if err != nil {
			return err
		}
		if local {
			continue
		}
		failure, err := checkAttempt(ctx, executor, results, workID, a.ExecutionRequestID, stopping)
		if err != nil {
			return err
		}
		tally.checked++
		if stopping && failure == nil {
			tally.cancelled++
		}
		if failure != nil {
			tally.retry = append(tally.retry, *failure)
		}
	}
	return nil
}

// checkAttempt asks the executor about one accepted request: a cancel when stopping, a status otherwise, and records
// the answer. An executor call that fails, or that answers for another request, is returned as a failure for the next
// pass, and nothing is recorded. A request the executor does not know, after it was acknowledged, is recorded as an
// unknown effect. A failure to record is returned as an error.
func checkAttempt(ctx context.Context, executor workstate.Executor, results *RecordResult, workID, execID string, stopping bool) (*DeliveryFailure, error) {
	var (
		rep workstate.ExecutionReport
		err error
	)
	if stopping {
		rep, err = executor.Cancel(ctx, execID)
	} else {
		rep, err = executor.Status(ctx, execID)
	}
	if err != nil {
		return &DeliveryFailure{WorkID: workID, ExecutionRequestID: execID, Err: err.Error()}, nil
	}
	if rep.ExecutionRequestID != execID {
		return &DeliveryFailure{WorkID: workID, ExecutionRequestID: execID, Err: fmt.Sprintf("executor answered execution request %q for %q", rep.ExecutionRequestID, execID)}, nil
	}
	if rep.Status == workstate.ExecutionUnknownRequest {
		rep = workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionUnknownEffect, Reason: reasonLostRequest}
	}
	if results.grace.waits(rep, stopping) {
		return nil, nil
	}
	if err := recordReport(ctx, results, workID, rep); err != nil {
		return nil, fmt.Errorf("record report of execution request %q: %w", execID, err)
	}
	return nil, nil
}

// dispatchFastSlots is how many fast status or cancel calls the computer runs at once (IMPL-083 phase 2, design fix C).
const dispatchFastSlots = 4

// dispatchSafetySlots is how many of the fast slots the safety pass may fill; the last slot waits for point signals.
const dispatchSafetySlots = 3

// dispatchFastDeadline is the client deadline of one fast call, passed to the executor as its context (design fix C).
const dispatchFastDeadline = 120 * time.Millisecond

// dispatchTimeoutsToLong is how many timeouts in a row of one attempt move it to the long reconciliation queue.
const dispatchTimeoutsToLong = 2

// dispatchFastBackoff is the first wait after a failed or timed-out fast call.
const dispatchFastBackoff = 100 * time.Millisecond

// dispatchAckBackoff is how long an attempt waits while its execute request is not acknowledged yet.
const dispatchAckBackoff = 250 * time.Millisecond

// dispatchRetryCap bounds the backoff of the failed calls of the fast queue.
const dispatchRetryCap = 5 * time.Second

// dispatchPointQuiet waits across consecutive 250 ms point batches before admitting safety on the same work.
const dispatchPointQuiet = 500 * time.Millisecond

// dispatchDefaultSafetyDeferral is the pilot bridge timeout and the fallback if no bridge timeout is supplied.
const dispatchDefaultSafetyDeferral = 35 * time.Second

// Dispatch is the reconciliation of the accepted attempts as one queue beside the scheduler (IMPL-083 phase 2, design fix C). Its owner
// goroutine, [Dispatch.Run], keeps one pending record per execution request: the point signals of the runs wait and the safety
// candidates of the reconciliation pass are merged into the same record, and workers ask the executor for it. Up to
// dispatchFastSlots fast calls run at once, one per work, and the last slot is kept for point signals. A call that timed out twice
// in a row moves its record to the long queue, which has one worker and the bridge timeout. The calls run outside the store
// transactions; their answers are recorded through [RecordResult], which serializes the writes on the store connection.
type Dispatch struct {
	uc                *Reconcile
	clk               ports.Clock
	logger            *slog.Logger
	covered           func(AttemptRef) bool
	in                chan []dispatchSignal
	exited            chan struct{}
	attempt           func(context.Context, dispatchBatch) []dispatchDone
	maxSafetyDeferral time.Duration
	network           dispatchNetwork
	currentRun        func(context.Context, AttemptRef) (bool, error)
	timing            func(DispatchTiming)
}

// NewDispatch builds the queue over the reconciliation uc, with the clock that times its backoffs and the logger of its failures.
func NewDispatch(uc *Reconcile, clk ports.Clock, logger *slog.Logger) *Dispatch {
	d := &Dispatch{
		uc: uc, clk: clk, logger: logger, in: make(chan []dispatchSignal), exited: make(chan struct{}),
		maxSafetyDeferral: dispatchDefaultSafetyDeferral,
	}
	d.attempt = d.work
	return d
}

// WithSafetyDeferralLimit sets how long recent point traffic can defer safety on a free work slot. Set it before Run.
func (d *Dispatch) WithSafetyDeferralLimit(limit time.Duration) *Dispatch {
	if limit > 0 {
		d.maxSafetyDeferral = limit
	}
	return d
}

// WithRunCoverage keeps attempts covered by a healthy runs wait out of the safety pass, except when they are stopping.
// Set it before starting the dispatch. The supplied coverage lookup must be safe to call concurrently.
func (d *Dispatch) WithRunCoverage(covered func(AttemptRef) bool) *Dispatch {
	d.covered = covered
	return d
}

// WithCurrentRun optionally checks the local binding before opening the result transaction. Set it before Run.
func (d *Dispatch) WithCurrentRun(check func(context.Context, AttemptRef) (bool, error)) *Dispatch {
	d.currentRun = check
	return d
}

// WithTiming reports completed assignments after their slot is released. Set it before Run.
func (d *Dispatch) WithTiming(report func(DispatchTiming)) *Dispatch {
	d.timing = report
	return d
}

// DispatchTiming records the lifetime and applied results of one reconciliation assignment.
type DispatchTiming struct {
	AssignedAt time.Time
	ReleasedAt time.Time
	Point      bool
	Results    []DispatchTimingResult
	// NetworkCalls counts calls to Status and Cancel. WorkReads counts loads of the eligibility snapshot.
	NetworkCalls int
	WorkReads    int
	// Queue covers worker start, response handoff and slot release. SQL covers reads outside the result transaction.
	// Network and Write are elapsed phase totals and may overlap within a multi-point assignment.
	Queue, Network, SQL, Write time.Duration
}

// DispatchTimingResult records when a final result was applied, or whether a pending execute ACK prevented the read.
// AppliedAt is zero if there was no final result.
type DispatchTimingResult struct {
	ExecutionRequestID string
	AppliedAt          time.Time
	WaitingForAck      bool
}

// errDispatchStopped is returned by [Dispatch.Safety] once [Dispatch.Run] has returned.
var errDispatchStopped = errors.New("reconciliation queue has stopped")

// Safety adds the open accepted attempts of the named works to the queue as safety candidates (IMPL-083 phase 2, design fix C). The pass
// reads each work once, and an attempt whose record is already pending keeps its record: the safety pass only fills the gaps.
func (d *Dispatch) Safety(ctx context.Context, workIDs []string) error {
	return d.safety(ctx, workIDs, false)
}

// Startup queues startup recovery. An active page already supplies the initial status read for its known runs.
func (d *Dispatch) Startup(ctx context.Context, workIDs []string) error {
	return d.safety(ctx, workIDs, true)
}

func (d *Dispatch) safety(ctx context.Context, workIDs []string, startup bool) error {
	pending, err := pendingExecutions(ctx, d.uc.outbox)
	if err != nil {
		return err
	}
	var sig []dispatchSignal
	for _, id := range workIDs {
		st, err := d.uc.store.Load(ctx, id)
		if err != nil {
			return fmt.Errorf("reconcile work %q: %w", id, err)
		}
		for _, a := range st.Attempts {
			stopping := attemptItemStopping(st, a.ExecutionRequestID)
			unknownStop := a.Outcome == work.OutcomeUnknownEffect && stopping
			if (a.Outcome != work.OutcomeOpen && !unknownStop) || pending[a.ExecutionRequestID] {
				continue
			}
			ref := AttemptRef{WorkID: id, ExecutionRequestID: a.ExecutionRequestID}
			if startup && !stopping && d.covered != nil && d.covered(ref) {
				continue
			}
			sig = append(sig, dispatchSignal{ref: ref, startup: startup, stopping: stopping})
		}
	}
	if len(sig) == 0 {
		return nil
	}
	select {
	case d.in <- sig:
		return nil
	case <-d.exited:
		return errDispatchStopped
	case <-ctx.Done():
		return ctx.Err()
	}
}

// dispatchSignal is one attempt handed to the queue. A safety snapshot can flag a stop even if the run token has not changed.
type dispatchSignal struct {
	ref      AttemptRef
	point    bool
	startup  bool
	stopping bool
	ack      *dispatchPointAck
}

type dispatchPointAck struct {
	remaining int
	published chan struct{}
}

func (a *dispatchPointAck) confirm() {
	if a != nil {
		a.remaining--
		if a.remaining == 0 {
			close(a.published)
		}
	}
}

// dispatchOutcome is what one worker call ended with.
type dispatchOutcome int

const (
	// dispatchSettled means the attempt is closed, or its executor answer is recorded.
	dispatchSettled dispatchOutcome = iota
	// dispatchWaitAck means the execute request is not acknowledged yet, so the executor has not accepted the attempt.
	dispatchWaitAck
	// dispatchFailed means the executor call failed or answered for another request; nothing is recorded.
	dispatchFailed
	// dispatchTimedOut means the call ended by its deadline: the fast deadline, or the bridge timeout of the long call.
	dispatchTimedOut
)

// dispatchJob is one assignment of a worker: the attempt, the observation it answers, and the queue it runs in.
type dispatchJob struct {
	workID   string
	execID   string
	runID    string
	obs      uint64
	version  *dispatchObservation
	assigned time.Time
	point    bool
	baseline bool
	startup  bool
	long     bool
}

// dispatchObservation orders publication of a new observation against commit of the result for this execution request.
type dispatchObservation struct {
	commit sync.Mutex
	latest atomic.Uint64
	ready  chan<- struct{}
}

func (o *dispatchObservation) releaseCommit() {
	o.commit.Unlock()
	select {
	case o.ready <- struct{}{}:
	default:
	}
}

func (j dispatchJob) current() bool { return j.version.latest.Load() == j.obs }

func (j dispatchJob) lockCurrent() func() {
	j.version.commit.Lock()
	if !j.current() {
		j.version.releaseCommit()
		return nil
	}
	return j.version.releaseCommit
}

// dispatchBatch owns one work slot for the ready point observations of a work, or one assignment from a safety queue.
type dispatchBatch []dispatchJob

// dispatchDone is the answer of one worker to the owner goroutine. err is a store failure that stops the queue.
type dispatchDone struct {
	workID  string
	execID  string
	runID   string
	obs     uint64
	long    bool
	outcome dispatchOutcome
	failure string
	applied time.Time
	waitAck bool
	called  bool
	reads   int
	queue   time.Duration
	network time.Duration
	sql     time.Duration
	write   time.Duration
	err     error
}

type dispatchCompleted struct {
	batch       dispatchBatch
	results     []dispatchDone
	startedAt   time.Time
	completedAt time.Time
}

// dispatchEntry is the pending record of one execution request. obs numbers the latest signal, so an answer to an older one does not
// clear a newer signal; since is when the record was first signalled; notBefore is when it may be asked again.
type dispatchEntry struct {
	workID    string
	execID    string
	runID     string
	obs       uint64
	version   dispatchObservation
	since     time.Time
	notBefore time.Time
	point     bool
	baseline  bool
	startup   bool
	stopping  bool
	inflight  bool
	long      bool
	timeouts  int
	fails     int
	failure   string
}

// dispatchWorkActivity tracks the quiet window and the cap on the current deferral of safety for a work.
type dispatchWorkActivity struct {
	quietAt    time.Time
	deferUntil time.Time
}

// dispatchQueue owns pending records, worker slots and the recent point activity of works.
type dispatchQueue struct {
	entries           map[string]*dispatchEntry
	deferred          map[string][]dispatchSignal
	commitReady       chan struct{}
	busy              map[string]bool
	activity          map[string]dispatchWorkActivity
	maxSafetyDeferral time.Duration
	safetyWake        time.Time
	fast              int
	long              bool
	seq               uint64
}

func newDispatchQueue(maxSafetyDeferral time.Duration) *dispatchQueue {
	return &dispatchQueue{
		entries: make(map[string]*dispatchEntry), busy: make(map[string]bool),
		deferred: make(map[string][]dispatchSignal), commitReady: make(chan struct{}, 1),
		activity: make(map[string]dispatchWorkActivity), maxSafetyDeferral: maxSafetyDeferral,
	}
}

// Run owns the queue until ctx ends (IMPL-083 phase 2, design fix C). It takes the point signals of the runs wait from points, and the
// safety candidates of [Dispatch.Safety]; it returns when ctx ends, after its workers have stopped, or with the first store failure.
func (d *Dispatch) Run(ctx context.Context, points <-chan AttemptPoints) error {
	defer close(d.exited)
	jobs, stopJobs := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() {
		stopJobs()
		workers.Wait()
	}()
	q := newDispatchQueue(d.maxSafetyDeferral)
	done := make(chan dispatchCompleted)
	for {
		// A point already waiting to be received gets the slot freed by a completed safety call.
		select {
		case page, ok := <-points:
			if !ok {
				points = nil
			}
			q.mergePoints(page, d.clk.Now())
		default:
		}
		now := d.clk.Now()
		q.publishDeferred(now)
		for _, batch := range q.start(now) {
			workers.Add(1)
			go func(batch dispatchBatch) {
				defer workers.Done()
				started := d.clk.Now()
				results := d.attempt(jobs, batch)
				res := dispatchCompleted{batch: batch, results: results, startedAt: started, completedAt: d.clk.Now()}
				select {
				case done <- res:
				case <-jobs.Done():
				}
			}(batch)
		}
		var timer *time.Timer
		var wake <-chan time.Time
		if next, ok := q.nextReady(now); ok {
			timer = time.NewTimer(next.Sub(d.clk.Now()))
			wake = timer.C
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return nil
		case page, ok := <-points:
			if !ok {
				points = nil
			}
			q.mergePoints(page, d.clk.Now())
		case sig := <-d.in:
			q.merge(sig, d.clk.Now())
		case res := <-done:
			if err := q.finish(res.results, d.clk.Now(), d.logger); err != nil {
				if timer != nil {
					timer.Stop()
				}
				return err
			}
			if d.timing != nil {
				d.reportTiming(res)
			}
		case <-q.commitReady:
		case <-wake:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (q *dispatchQueue) mergePoints(page AttemptPoints, now time.Time) {
	signals := pointSignals(page.Refs)
	if page.Published != nil {
		if len(signals) == 0 {
			close(page.Published)
			return
		}
		ack := &dispatchPointAck{remaining: len(signals), published: page.Published}
		for i := range signals {
			signals[i].ack = ack
		}
	}
	q.merge(signals, now)
}

func (d *Dispatch) reportTiming(res dispatchCompleted) {
	first := res.batch[0]
	released := d.clk.Now()
	timing := DispatchTiming{
		AssignedAt: first.assigned, ReleasedAt: released, Point: first.point,
		Queue:   res.startedAt.Sub(first.assigned) + released.Sub(res.completedAt),
		Results: make([]DispatchTimingResult, 0, len(res.results)),
	}
	for _, r := range res.results {
		timing.Results = append(timing.Results, DispatchTimingResult{ExecutionRequestID: r.execID, AppliedAt: r.applied, WaitingForAck: r.waitAck})
		if r.called {
			timing.NetworkCalls++
		}
		timing.WorkReads += r.reads
		timing.Queue += r.queue
		timing.Network += r.network
		timing.SQL += r.sql
		timing.Write += r.write
	}
	d.timing(timing)
}

// pointSignals keeps first observations on the safety path and gives later changes point priority.
func pointSignals(refs []AttemptRef) []dispatchSignal {
	sig := make([]dispatchSignal, 0, len(refs))
	for _, r := range refs {
		sig = append(sig, dispatchSignal{ref: r, point: !r.Baseline})
	}
	return sig
}

// merge defers a signal that is ordered after the attempt's commit. Unrelated signals can still enter pending.
func (q *dispatchQueue) merge(sig []dispatchSignal, now time.Time) {
	for _, s := range sig {
		id := s.ref.ExecutionRequestID
		if len(q.deferred[id]) != 0 || !q.tryPublish(s, now) {
			q.deferred[id] = append(q.deferred[id], s)
			continue
		}
		s.ack.confirm()
	}
}

func (q *dispatchQueue) publishDeferred(now time.Time) {
	for id, signals := range q.deferred {
		for len(signals) != 0 && q.tryPublish(signals[0], now) {
			signals[0].ack.confirm()
			signals = signals[1:]
		}
		if len(signals) == 0 {
			delete(q.deferred, id)
		} else {
			q.deferred[id] = signals
		}
	}
}

// tryPublish gives points and newly seen stops a fresh observation. Ordinary safety refreshes preserve the pending order and retries.
func (q *dispatchQueue) tryPublish(s dispatchSignal, now time.Time) bool {
	id := s.ref.ExecutionRequestID
	e, ok := q.entries[id]
	rebound := ok && s.ref.RunID != "" && e.runID != s.ref.RunID
	newStop := ok && s.stopping && !e.stopping
	if !ok {
		e = &dispatchEntry{workID: s.ref.WorkID, execID: id, since: now, notBefore: now, startup: s.startup}
		e.version.ready = q.commitReady
		q.entries[id] = e
	} else if !rebound && !newStop && !s.point && (!s.ref.Baseline || e.point) && (s.startup || !e.startup) {
		return true
	}
	if !e.version.commit.TryLock() {
		return false
	}
	defer e.version.commit.Unlock()
	if rebound {
		e.point, e.baseline, e.long = false, false, false
		e.timeouts, e.fails, e.failure = 0, 0, ""
	}
	e.startup = e.startup && s.startup
	e.stopping = e.stopping || s.stopping
	if s.ref.RunID != "" {
		e.runID = s.ref.RunID
	}
	if s.point {
		e.point = true
		activity := q.activity[e.workID]
		activity.quietAt = now.Add(dispatchPointQuiet)
		q.activity[e.workID] = activity
	}
	e.baseline = e.baseline || s.ref.Baseline
	q.seq++
	e.obs = q.seq
	e.version.latest.Store(e.obs)
	if !e.inflight {
		e.notBefore = now
	}
	return true
}

// start visits works in first-signal order. It groups the ready points of a work in observation order when a slot is free.
// One fast worker may run per work, with dispatchSafetySlots available to safety and one long worker for the oldest ready long record.
func (q *dispatchQueue) start(now time.Time) []dispatchBatch {
	q.safetyWake = time.Time{}
	var fastReady, longReady []*dispatchEntry
	since := make(map[string]time.Time)
	pointPending := make(map[string]bool)
	for _, e := range q.entries {
		if e.point && !e.long {
			pointPending[e.workID] = true
		}
		if e.inflight || e.notBefore.After(now) {
			continue
		}
		if e.long {
			longReady = append(longReady, e)
			continue
		}
		if q.busy[e.workID] {
			continue
		}
		fastReady = append(fastReady, e)
		if s, ok := since[e.workID]; !ok || e.since.Before(s) {
			since[e.workID] = e.since
		}
	}
	safety := make(map[string]safetyAdmission)
	for _, e := range fastReady {
		if _, ok := safety[e.workID]; !e.point && !ok {
			safety[e.workID] = q.planSafety(e.workID, now, pointPending[e.workID])
		}
	}
	for workID, activity := range q.activity {
		if !pointPending[workID] && !activity.quietAt.After(now) && safety[workID] == safetyAllowed {
			delete(q.activity, workID)
		}
	}
	sort.Slice(fastReady, func(i, j int) bool {
		a, b := fastReady[i], fastReady[j]
		if sa, sb := since[a.workID], since[b.workID]; !sa.Equal(sb) {
			return sa.Before(sb)
		}
		if a.workID != b.workID {
			return a.workID < b.workID
		}
		if a.point != b.point {
			return a.point != (safety[a.workID] == safetyDue)
		}
		// Once safety can use the work's slot, send its cancels ahead of routine status reads.
		if !a.point && a.stopping != b.stopping {
			return a.stopping
		}
		return a.obs < b.obs
	})
	var jobs []dispatchBatch
	for len(fastReady) > 0 && q.fast < dispatchFastSlots {
		e := fastReady[0]
		fastReady = fastReady[1:]
		if q.busy[e.workID] || (!e.point && (q.fast >= dispatchSafetySlots || safety[e.workID] == safetyDeferred)) {
			continue
		}
		q.busy[e.workID] = true
		q.fast++
		if !e.point && safety[e.workID] == safetyDue {
			activity := q.activity[e.workID]
			activity.deferUntil = time.Time{}
			q.activity[e.workID] = activity
		}
		batch := dispatchBatch{e.start(now)}
		if e.point {
			for len(fastReady) > 0 && fastReady[0].workID == e.workID && fastReady[0].point {
				batch = append(batch, fastReady[0].start(now))
				fastReady = fastReady[1:]
			}
		}
		jobs = append(jobs, batch)
	}
	if !q.long && len(longReady) > 0 {
		sort.Slice(longReady, func(i, j int) bool {
			a, b := longReady[i], longReady[j]
			if !a.notBefore.Equal(b.notBefore) {
				return a.notBefore.Before(b.notBefore)
			}
			return a.obs < b.obs
		})
		e := longReady[0]
		q.long = true
		jobs = append(jobs, dispatchBatch{e.start(now)})
	}
	return jobs
}

type safetyAdmission uint8

const (
	safetyAllowed safetyAdmission = iota
	safetyDeferred
	safetyDue
)

// planSafety starts the bound on the first deferral, including when a point is waiting to retry.
func (q *dispatchQueue) planSafety(workID string, now time.Time, pointPending bool) safetyAdmission {
	activity := q.activity[workID]
	if !pointPending && !activity.quietAt.After(now) {
		return safetyAllowed
	}
	if activity.deferUntil.IsZero() {
		activity.deferUntil = now.Add(q.maxSafetyDeferral)
	}
	if !activity.deferUntil.After(now) {
		return safetyDue
	}
	q.activity[workID] = activity
	wake := activity.deferUntil
	if !pointPending && activity.quietAt.Before(wake) {
		wake = activity.quietAt
	}
	if q.safetyWake.IsZero() || wake.Before(q.safetyWake) {
		q.safetyWake = wake
	}
	return safetyDeferred
}

// start assigns the entry at its current observation and leaves newer observations for a later assignment.
func (e *dispatchEntry) start(now time.Time) dispatchJob {
	e.inflight = true
	return dispatchJob{
		workID: e.workID, execID: e.execID, runID: e.runID, obs: e.obs, version: &e.version, assigned: now,
		point: e.point, baseline: e.baseline, startup: e.startup, long: e.long,
	}
}

// nextReady returns the first retry or expiry of a safety deferral, if one waits.
func (q *dispatchQueue) nextReady(now time.Time) (time.Time, bool) {
	next, found := q.safetyWake, !q.safetyWake.IsZero()
	for _, e := range q.entries {
		if e.inflight || !e.notBefore.After(now) {
			continue
		}
		if !found || e.notBefore.Before(next) {
			next, found = e.notBefore, true
		}
	}
	return next, found
}

// finish releases the worker's slot once and applies each observation separately.
func (q *dispatchQueue) finish(results []dispatchDone, now time.Time, logger *slog.Logger) error {
	first := results[0]
	if first.long {
		q.long = false
	} else {
		q.fast--
		delete(q.busy, first.workID)
	}
	for _, r := range results {
		if r.err != nil {
			return r.err
		}
		q.finishAttempt(r, now, logger)
	}
	return nil
}

// finishAttempt retires the answered observation or leaves the record for retry or a newer observation.
func (q *dispatchQueue) finishAttempt(r dispatchDone, now time.Time, logger *slog.Logger) {
	e, ok := q.entries[r.execID]
	if !ok {
		return
	}
	e.inflight = false
	if r.runID != "" && e.runID != r.runID {
		e.notBefore = now
		return
	}
	if r.outcome != dispatchTimedOut {
		e.timeouts = 0
	}
	switch r.outcome {
	case dispatchSettled:
		e.fails = 0
		e.long = false
		if e.obs == r.obs {
			delete(q.entries, r.execID)
			return
		}
		e.notBefore = now
	case dispatchWaitAck:
		e.fails++
		e.notBefore = now.Add(dispatchAckBackoff)
	case dispatchFailed:
		e.fails++
		e.notBefore = now.Add(dispatchBackoff(e.fails, dispatchFastBackoff, dispatchRetryCap))
		if r.failure != "" && r.failure != e.failure {
			logger.Warn("executor call failed; asked again", slog.String("work", e.workID),
				slog.String("execution_request", e.execID), slog.String("error", r.failure))
		}
		e.failure = r.failure
	case dispatchTimedOut:
		e.timeouts++
		switch {
		case r.long:
			e.notBefore = now.Add(dispatchBackoff(e.timeouts, time.Second, dispatchLongCap))
		case e.timeouts >= dispatchTimeoutsToLong:
			e.long = true
			e.notBefore = now
			logger.Info("executor timed out twice; the attempt waits in the long reconciliation queue",
				slog.String("work", e.workID), slog.String("execution_request", e.execID))
		default:
			e.notBefore = now.Add(dispatchFastBackoff)
		}
	}
	if e.obs != r.obs {
		e.notBefore = now
	}
}

// dispatchLongCap bounds the backoff of the long queue after a timeout of its call.
const dispatchLongCap = 10 * time.Second

// dispatchBackoff returns base doubled for each attempt after the first, bounded by limit.
func dispatchBackoff(attempt int, base, limit time.Duration) time.Duration {
	d := base
	for i := 1; i < attempt && d < limit; i++ {
		d *= 2
	}
	return min(d, limit)
}

// work loads the work and execute acknowledgements once and keeps status calls and result writes in observation order.
func (d *Dispatch) work(ctx context.Context, batch dispatchBatch) []dispatchDone {
	first := batch[0]
	readAt := d.clk.Now()
	st, err := d.uc.store.Load(ctx, first.workID)
	if err != nil {
		return []dispatchDone{{workID: first.workID, long: first.long, err: fmt.Errorf("reconcile work %q: %w", first.workID, err)}}
	}
	pending, err := pendingExecutions(ctx, d.uc.outbox)
	if err != nil {
		return []dispatchDone{{workID: first.workID, long: first.long, err: err}}
	}
	read := d.clk.Now().Sub(readAt)
	var results []dispatchDone
	if len(batch) > 1 && !slices.ContainsFunc(batch, func(job dispatchJob) bool { return attemptItemStopping(st, job.execID) }) {
		results = d.processBatch(ctx, st, pending, batch)
	} else {
		results = make([]dispatchDone, 0, len(batch))
		for _, job := range batch {
			r := d.recordObservation(ctx, d.fetchObservation(ctx, st, pending, job))
			results = append(results, r)
			if r.err != nil {
				break
			}
		}
	}
	results[0].reads = 1
	results[0].sql += read
	return results
}

type dispatchReply struct {
	job       dispatchJob
	done      dispatchDone
	report    workstate.ExecutionReport
	received  time.Time
	open      bool
	stopping  bool
	succeeded bool
}

// processBatch uses one sequential network reader for statuses. Recording one answer can run alongside the next call, while
// each answer still commits in order and the request fence stays held until its answer is handled.
func (d *Dispatch) processBatch(ctx context.Context, st work.State, pending map[string]bool, batch dispatchBatch) []dispatchDone {
	calls, cancel := context.WithCancel(ctx)
	defer cancel()
	replies := make(chan dispatchReply)
	go func() {
		defer close(replies)
		for _, job := range batch {
			if calls.Err() != nil {
				return
			}
			reply := d.fetchObservation(calls, st, pending, job)
			select {
			case replies <- reply:
			case <-calls.Done():
				d.releaseObservation(reply)
				return
			}
		}
	}()
	results := make([]dispatchDone, 0, len(batch))
	var failed bool
	for reply := range replies {
		if failed {
			d.releaseObservation(reply)
			continue
		}
		r := d.recordObservation(ctx, reply)
		results = append(results, r)
		if r.err != nil {
			failed = true
			cancel()
		}
	}
	if len(results) == 0 {
		first := batch[0]
		return []dispatchDone{{workID: first.workID, long: first.long, err: ctx.Err()}}
	}
	return results
}

func (d *Dispatch) releaseObservation(reply dispatchReply) {
	if reply.done.called {
		d.network.release(reply.job.execID, reply.job.long)
	}
}

// fetchObservation checks admission from the shared snapshot and calls the executor with the per-request deadline.
func (d *Dispatch) fetchObservation(ctx context.Context, st work.State, pending map[string]bool, job dispatchJob) dispatchReply {
	reply := dispatchReply{job: job, done: dispatchDone{
		workID: job.workID, execID: job.execID, runID: job.runID, obs: job.obs, long: job.long, outcome: dispatchFailed,
	}}
	r := &reply.done
	a, ok := attemptOf(st, job.execID)
	stopping := attemptItemStopping(st, job.execID)
	if !ok || (a.Outcome != work.OutcomeOpen && (a.Outcome != work.OutcomeUnknownEffect || !stopping)) {
		r.outcome = dispatchSettled
		return reply
	}
	reply.open, reply.stopping = a.Outcome == work.OutcomeOpen, stopping
	if pending[job.execID] {
		r.outcome = dispatchWaitAck
		r.waitAck = true
		return reply
	}
	// A page can begin covering a run after the safety pass queued it, especially during startup.
	if job.startup && !job.point && !job.baseline && !job.long && !stopping && d.covered != nil && d.covered(AttemptRef{WorkID: job.workID, ExecutionRequestID: job.execID}) {
		r.outcome = dispatchSettled
		return reply
	}
	if !d.network.take(job.execID, job.long) {
		r.outcome = dispatchWaitAck
		return reply
	}
	r.called = true
	callCtx, cancel := ctx, context.CancelFunc(func() {})
	if !job.long {
		callCtx, cancel = context.WithTimeout(ctx, dispatchFastDeadline)
	}
	callCtx = context.WithValue(callCtx, reconcileCallKey{}, reconcileCall{
		ref: AttemptRef{WorkID: job.workID, ExecutionRequestID: job.execID, RunID: job.runID}, safety: !job.point, assigned: job.assigned,
		current: job.current,
	})
	started := d.clk.Now()
	rep, err := d.call(callCtx, job.execID, stopping)
	reply.received = d.clk.Now()
	r.network = reply.received.Sub(started)
	cancel()
	if err != nil {
		if ctx.Err() == nil && isTimeout(err) {
			r.outcome = dispatchTimedOut
		}
		r.failure = err.Error()
		return reply
	}
	if rep.ExecutionRequestID != job.execID {
		r.failure = fmt.Sprintf("executor answered execution request %q for %q", rep.ExecutionRequestID, job.execID)
		return reply
	}
	reply.report, reply.succeeded = rep, true
	return reply
}

// recordObservation rechecks the run binding and applies a successful reply through the usual result recorder.
func (d *Dispatch) recordObservation(ctx context.Context, reply dispatchReply) dispatchDone {
	defer d.releaseObservation(reply)
	job, r, rep := reply.job, reply.done, reply.report
	if !reply.succeeded {
		return r
	}
	r.queue = d.clk.Now().Sub(reply.received)
	if !job.current() || (job.runID != "" && rep.RunID != "" && rep.RunID != job.runID) {
		r.outcome = dispatchSettled
		return r
	}
	runID := job.runID
	if runID == "" && reply.open {
		runID = rep.RunID
	}
	// An unknown-effect stop is recoverable by execution request even after it leaves the open-runs view.
	if runID != "" && d.currentRun != nil {
		start := d.clk.Now()
		binding, err := d.currentRun(ctx, AttemptRef{WorkID: job.workID, ExecutionRequestID: job.execID, RunID: runID})
		r.sql = d.clk.Now().Sub(start)
		if err != nil {
			r.err = err
			return r
		}
		if !binding || !job.current() {
			r.outcome = dispatchSettled
			return r
		}
	}
	if rep.Status == workstate.ExecutionUnknownRequest {
		rep = workstate.ExecutionReport{ExecutionRequestID: job.execID, Status: workstate.ExecutionUnknownEffect, Reason: reasonLostRequest}
	}
	if d.uc.results.grace.waits(rep, reply.stopping) {
		// The attempt stays open, so the next pass over the open attempts asks again.
		r.outcome = dispatchSettled
		return r
	}
	start := d.clk.Now()
	ctx = workstate.WithResultCommitGuard(ctx, workstate.ResultCommitGuard{
		ExecutionRequestID: job.execID, RunID: runID, LockCurrent: job.lockCurrent,
	})
	applied, err := applyReport(ctx, d.uc.results, job.workID, rep, job.current)
	recorded := d.clk.Now()
	r.write = recorded.Sub(start)
	if errors.Is(err, workstate.ErrSupersededResult) {
		r.outcome = dispatchSettled
		return r
	}
	if err != nil {
		r.err = fmt.Errorf("record report of execution request %q: %w", job.execID, err)
		return r
	}
	if d.timing != nil && applied {
		r.applied = recorded
	}
	r.outcome = dispatchSettled
	return r
}

// call asks the executor for one execution request: a cancel when its item is stopping, a status otherwise.
func (d *Dispatch) call(ctx context.Context, execID string, stopping bool) (workstate.ExecutionReport, error) {
	if stopping {
		return d.uc.executor.Cancel(ctx, execID)
	}
	return d.uc.executor.Status(ctx, execID)
}

// isTimeout reports whether err is a deadline of a call: the context deadline, or a timeout of the transport.
func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &t) && t.Timeout())
}

// attemptOf returns the attempt of the execution request in st.
func attemptOf(st work.State, execID string) (work.Attempt, bool) {
	for _, a := range st.Attempts {
		if a.ExecutionRequestID == execID {
			return a, true
		}
	}
	return work.Attempt{}, false
}
