package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// stop asks the owner to stop one item, as a command does; the reconciliation then sends the cancel of its open attempt.
func (r *f2Rig) stop(id, item string) {
	r.t.Helper()
	if _, err := workruntime.NewCommand(r.store).Execute(r.ctx, workruntime.CommandRequest{WorkID: id, CommandID: "stop-" + item, Actor: "owner", Origin: threadcore.OriginHuman, Op: work.StopInput{ItemID: item, ActorID: "owner"}}); err != nil {
		r.t.Fatalf("stop %s: %v", item, err)
	}
}

// f2Commit is one change the Core committed in the series: its batch, its work, and the time of the commit.
type f2Commit struct {
	batch  int
	workID string
	at     time.Time
}

type f2Pair struct{ start, end time.Time }

// f2Stats returns the median, the 95th percentile and the maximum of the durations.
func f2Stats(d []time.Duration) (p50, p95, most time.Duration) {
	if len(d) == 0 {
		return 0, 0, 0
	}
	slices.Sort(d)
	return d[len(d)/2], d[(len(d)*95)/100], d[len(d)-1]
}

// runF2Series commits batches of changes through the real HTTP path and measures, for each committed change, the time from the Core
// commit to the store showing its result. Every batch commits k changes in each of workCount works, and the batches come 251 ms apart.
// Before the first batch and in the middle, k attempts per work are stopped; their cancels answer after 2 s, and statuses after 100 ms. With continuous, the
// reconciliation pass runs every 5 s, the pilot interval, beside the batches.
func runF2Series(t *testing.T, workCount, k, batches, minOpen int, continuous, safety, assertBound bool) {
	t.Helper()
	r := newF2Rig(t)
	r.core.mu.Lock()
	r.core.waitPoll = 250 * time.Millisecond
	r.core.mu.Unlock()
	if minOpen == 0 {
		r.watch()
	}
	ids := make([]string, workCount)
	perWork := max(minOpen, 2*k+k*batches)
	for w := range ids {
		ids[w] = fmt.Sprintf("series-%d", w)
		items := make([]string, perWork)
		for i := range items {
			items[i] = fmt.Sprintf("i%03d", i)
		}
		r.work(ids[w], items...)
	}
	r.start(ids...)
	if minOpen == 0 {
		r.core.setStatusDelay(100 * time.Millisecond)
	} else {
		r.watch()
	}
	execs := make(map[string]map[string]string, workCount)
	measure := make(map[string][]string, workCount)
	for _, id := range ids {
		execs[id] = r.execs(id)
		if n := len(execs[id]); n != perWork {
			t.Fatalf("work %s has %d open attempts, want %d", id, n, perWork)
		}
		for i := k; i < perWork; i++ {
			if i >= k+k*batches && i < 2*k+k*batches {
				continue // Reserved for mid-series cancels.
			}
			measure[id] = append(measure[id], execs[id][fmt.Sprintf("i%03d", i)])
		}
		if minOpen != 0 {
			// Sample adjacent pairs across the watch order of the full 512-run fixture.
			ordered := measure[id]
			slices.Sort(ordered)
			for batch := range batches {
				start := batch * len(ordered) / batches
				copy(ordered[batch*k:batch*k+k], ordered[start:start+k])
			}
		}
	}
	item := func(i int) string { return fmt.Sprintf("i%03d", i) }
	stopped := map[string]bool{}
	midCancels := map[string]bool{}
	stopAt := func(id string, i int) {
		r.core.setCancelDelay(execs[id][item(i)], 2*time.Second)
		stopped[execs[id][item(i)]] = true
		r.stop(id, item(i))
	}
	// The startup read: every open attempt is read once before the measured series. Its time is logged apart from the series.
	startup := time.Now()
	for _, id := range ids {
		for _, e := range execs[id] {
			f2WaitFor(t, 60*time.Second, "the startup read of an open attempt", func() bool { return r.core.statusCallsOf(e) >= 1 })
		}
	}
	t.Logf("startup: %d open attempts read in %v", workCount*perWork, time.Since(startup))
	r.core.setStatusDelay(100 * time.Millisecond)
	if safety {
		for _, id := range ids {
			for j := range k {
				stopAt(id, j)
			}
		}
		r.tick(ids...)
		select {
		case first := <-r.core.cancelStart:
			if !stopped[first] {
				t.Fatalf("first safety cancel was for an unexpected execution request %q", first)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("startup safety did not send a slow cancel")
		}
	}

	stopPass := make(chan struct{})
	passesDone := make(chan struct{})
	go func() {
		defer close(passesDone)
		if !safety || !continuous {
			return
		}
		pass := time.NewTicker(5 * time.Second)
		defer pass.Stop()
		for {
			select {
			case <-stopPass:
				return
			case <-r.ctx.Done():
				return
			case <-pass.C:
				if err := r.disp.Safety(r.ctx, ids); err != nil {
					return
				}
			}
		}
	}()

	committed := map[string]f2Commit{}

	pace := time.NewTicker(251 * time.Millisecond)
	defer pace.Stop()
	for b := range batches {
		if b > 0 {
			<-pace.C
		}
		if safety && b == 0 && !r.core.cancelOverlaps(stopped) {
			t.Error("no slow safety cancel overlaps the first measured batch")
		}
		if safety && b == batches/2 {
			for _, id := range ids {
				for j := range k {
					i := k + k*batches + j
					stopAt(id, i)
					midCancels[execs[id][item(i)]] = true
				}
			}
			r.tick(ids...)
		}
		for _, id := range ids {
			for j := range k {
				exec := measure[id][b*k+j]
				committed[exec] = f2Commit{batch: b, workID: id, at: time.Now()}
				r.core.commit(exec, workbridgev1.StatusSucceeded)
			}
		}
	}

	deadline := time.Now().Add(15 * time.Second)
	var applied map[string]time.Time
	var assignmentsDone []workruntime.DispatchTiming
	for {
		applied, assignmentsDone = r.counter.resultTimings()
		missing := 0
		for exec := range committed {
			if applied[exec].IsZero() {
				missing++
			}
		}
		if missing == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d committed results were not applied within 15 s", missing)
		}
		<-time.After(5 * time.Millisecond)
	}
	close(stopPass)
	<-passesDone
	if len(midCancels) > 0 {
		wait := time.NewTimer(5 * time.Second)
		defer wait.Stop()
		for len(midCancels) > 0 {
			select {
			case exec := <-r.core.cancelStart:
				delete(midCancels, exec)
			case <-wait.C:
				t.Fatalf("%d cancels queued at mid-series never reached HTTP", len(midCancels))
			}
		}
	}
	final := make(map[string]work.Attempt, len(committed))
	for _, id := range ids {
		for _, attempt := range r.load(id).Attempts {
			final[attempt.ExecutionRequestID] = attempt
		}
	}

	peakSafety, assignments, callCounts := r.counter.safetyPeakAndAssignments()
	var apply, notify, queue, slot []time.Duration
	const windowBatches = 10
	windows := make([][]time.Duration, (batches+windowBatches-1)/windowBatches)
	pairs := make(map[struct {
		workID string
		batch  int
	}]f2Pair)
	for exec, c := range committed {
		if err := checkF2Final(final[exec]); err != nil {
			t.Errorf("execution %s: %v", exec, err)
		}
		if r.acked[exec].IsZero() {
			t.Errorf("execution %s has no local execute acknowledgement", exec)
		}
		apply = append(apply, applied[exec].Sub(c.at))
		commitAt, notifyAt, statusAt := r.core.timesOf(exec)
		if !commitAt.IsZero() && !notifyAt.IsZero() {
			notify = append(notify, notifyAt.Sub(commitAt))
		}
		if !notifyAt.IsZero() && !statusAt.IsZero() {
			delay := max(0, statusAt.Sub(notifyAt))
			queue = append(queue, delay)
			window := c.batch / windowBatches
			windows[window] = append(windows[window], delay)
		}
		start := assignments[exec]
		if start.IsZero() || (!statusAt.IsZero() && statusAt.Before(start)) {
			start = statusAt
		}
		if start.IsZero() {
			t.Errorf("execution %s has no status assignment", exec)
			continue
		}
		key := struct {
			workID string
			batch  int
		}{c.workID, c.batch}
		p := pairs[key]
		if p.start.IsZero() || start.Before(p.start) {
			p.start = start
		}
		if applied[exec].After(p.end) {
			p.end = applied[exec]
		}
		pairs[key] = p
	}
	for _, p := range pairs {
		slot = append(slot, p.end.Sub(p.start))
	}
	pointPairs := f2MeasuredPointGroups(committed, assignmentsDone)
	pairDurations := make([]time.Duration, 0, len(pointPairs))
	for _, pair := range pointPairs {
		pairDurations = append(pairDurations, pair.ReleasedAt.Sub(pair.AssignedAt))
	}
	fastDur, longDur, timeouts := r.counter.snapshot()
	fastP50, fastP95, fastMax := f2Stats(fastDur)
	longP50, longP95, longMax := f2Stats(longDur)
	t.Logf("calls: fast n=%d p50=%v p95=%v max=%v timeouts=%d; long n=%d p50=%v p95=%v max=%v", len(fastDur), fastP50, fastP95, fastMax, timeouts, len(longDur), longP50, longP95, longMax)
	t.Logf("network calls per assignment (count:assignments): %v", callCounts)
	p50, p95, applyMax := f2Stats(apply)
	t.Logf("commit to store: n=%d p50=%v p95=%v max=%v", len(apply), p50, p95, applyMax)
	p50, p95, most := f2Stats(notify)
	t.Logf("notification (commit to held answer): p50=%v p95=%v max=%v", p50, p95, most)
	p50, p95, queueMax := f2Stats(queue)
	t.Logf("queue (held answer to status arrival): p50=%v p95=%v max=%v", p50, p95, queueMax)
	p50, p95, batchMax := f2Stats(slot)
	t.Logf("work batch (first assignment to last result): n=%d p50=%v p95=%v max=%v", len(slot), p50, p95, batchMax)
	p50, pairP95, pairMax := f2Stats(pairDurations)
	t.Logf("multi-point (one assignment to slot release): n=%d p50=%v p95=%v max=%v", len(pairDurations), p50, pairP95, pairMax)
	logF2PairPhases(t, pointPairs)
	var queueP95s []time.Duration
	for i, elapsed := range windows {
		p50, p95, most := f2Stats(elapsed)
		t.Logf("queue window %d: n=%d p50=%v p95=%v max=%v", i+1, len(elapsed), p50, p95, most)
		if assertBound && len(elapsed) == 0 {
			t.Errorf("queue window %d has no held notifications matched to status calls", i+1)
		}
		queueP95s = append(queueP95s, p95)
	}
	t.Logf("peak fast calls in flight %d, safety %d", r.counter.peakFast(), peakSafety)
	// The pilot latency profile uses a healthy local stack (fix.md:75).
	checkLatency := assertBound && !raceEnabled
	if checkLatency && applyMax >= time.Second {
		t.Errorf("slowest commit to store took %v, want less than 1s", applyMax)
	}
	if checkLatency && queueMax > time.Second {
		t.Errorf("slowest notification to status arrival took %v, want at most 1s", queueMax)
	}
	if assertBound && k == 2 {
		if len(pairDurations) == 0 || len(slot) != workCount*batches {
			t.Errorf("pair timing coverage: %d multi-point slots, %d/%d workload pairs", len(pairDurations), len(slot), workCount*batches)
		}
		if checkLatency && pairMax >= 250*time.Millisecond {
			t.Errorf("slowest multi-point assignment took %v, want less than 250 ms", pairMax)
		}
		if checkLatency && batchMax >= 250*time.Millisecond {
			t.Errorf("slowest workload pair took %v from first assignment to last result, want less than 250 ms", batchMax)
		}
	}
	// An increase of a full fast call indicates accumulated work, even if all results still arrive within 1 s.
	if growth := f2QueueGrowth(queueP95s); checkLatency && growth >= 120*time.Millisecond {
		t.Errorf("queue p95 grew by %v between ten-batch windows, want less than one fast call (120 ms)", growth)
	}
	if peak := r.counter.peakFast(); peak > 4 {
		t.Errorf("fast calls in flight at once: %d, want at most 4", peak)
	}
	if peakSafety > 3 {
		t.Errorf("fast safety calls in flight at once: %d, want at most 3", peakSafety)
	}
}

func f2QueueGrowth(windows []time.Duration) time.Duration {
	var growth time.Duration
	if len(windows) == 0 {
		return growth
	}
	floor := windows[0]
	for _, window := range windows[1:] {
		growth = max(growth, window-floor)
		floor = min(floor, window)
	}
	return growth
}

func f2MeasuredPointGroups(committed map[string]f2Commit, assignments []workruntime.DispatchTiming) (groups []workruntime.DispatchTiming) {
	for _, timing := range assignments {
		if timing.Point && len(timing.Results) >= 2 && slices.ContainsFunc(timing.Results, func(r workruntime.DispatchTimingResult) bool {
			_, measured := committed[r.ExecutionRequestID]
			return measured
		}) {
			groups = append(groups, timing)
		}
	}
	return groups
}

func logF2PairPhases(t *testing.T, pairs []workruntime.DispatchTiming) {
	t.Helper()
	if len(pairs) == 0 {
		return
	}
	calls, reads := make(map[int]int), make(map[int]int)
	var queue, network, sql, write []time.Duration
	for _, p := range pairs {
		calls[p.NetworkCalls]++
		reads[p.WorkReads]++
		queue = append(queue, p.Queue)
		network = append(network, p.Network)
		sql = append(sql, p.SQL)
		write = append(write, p.Write)
	}
	t.Logf("point pair counts (count:assignments): network calls=%v work snapshot reads=%v", calls, reads)
	for _, phase := range []struct {
		name  string
		times []time.Duration
	}{{"queue", queue}, {"network", network}, {"SQL reads", sql}, {"write transaction", write}} {
		p50, p95, peak := f2Stats(phase.times)
		t.Logf("point pair phase %s (elapsed, phases may overlap): p50=%v p95=%v max=%v", phase.name, p50, p95, peak)
	}
}

func TestF2PairTimingUsesTheActualWorkAssignment(t *testing.T) {
	start := time.Unix(1000, 0)
	committed := map[string]f2Commit{
		"a": {workID: "work", batch: 0}, "b": {workID: "work", batch: 0},
		"c": {workID: "work", batch: 1}, "d": {workID: "work", batch: 1},
	}
	assignments := []workruntime.DispatchTiming{
		{
			Point: true, AssignedAt: start, ReleasedAt: start.Add(110 * time.Millisecond),
			Results: []workruntime.DispatchTimingResult{{ExecutionRequestID: "a", AppliedAt: start.Add(109 * time.Millisecond)}},
		},
		{
			Point: true, AssignedAt: start.Add(450 * time.Millisecond), ReleasedAt: start.Add(560 * time.Millisecond),
			Results: []workruntime.DispatchTimingResult{{ExecutionRequestID: "b", AppliedAt: start.Add(559 * time.Millisecond)}},
		},
		{
			Point: true, AssignedAt: start.Add(time.Second), ReleasedAt: start.Add(1220 * time.Millisecond),
			Results: []workruntime.DispatchTimingResult{
				{ExecutionRequestID: "c", AppliedAt: start.Add(1110 * time.Millisecond)},
				{ExecutionRequestID: "d", AppliedAt: start.Add(1219 * time.Millisecond)},
			},
		},
		{
			Point: true, AssignedAt: start.Add(2 * time.Second), ReleasedAt: start.Add(2280 * time.Millisecond),
			Results: []workruntime.DispatchTimingResult{
				{ExecutionRequestID: "b"}, {ExecutionRequestID: "retry"}, {ExecutionRequestID: "d"},
			},
		},
		{
			Point: true, AssignedAt: start.Add(3 * time.Second), ReleasedAt: start.Add(3250 * time.Millisecond),
			Results: []workruntime.DispatchTimingResult{{ExecutionRequestID: "a"}, {ExecutionRequestID: "c"}},
		},
	}
	got := f2MeasuredPointGroups(committed, assignments)
	if !slices.EqualFunc(got, assignments[2:], func(a, b workruntime.DispatchTiming) bool {
		return a.AssignedAt.Equal(b.AssignedAt) && a.ReleasedAt.Equal(b.ReleasedAt)
	}) {
		t.Fatalf("point groups = %v, want the three multi-point slots, including retries and different batches", got)
	}
}

func TestF2QueueGrowthBelowResultCeiling(t *testing.T) {
	windows := []time.Duration{60 * time.Millisecond, 90 * time.Millisecond, 210 * time.Millisecond, 80 * time.Millisecond}
	if got := f2QueueGrowth(windows); got != 150*time.Millisecond {
		t.Fatalf("queue growth = %v, want the maximum increase across windows (150 ms)", got)
	}
}

func checkF2Final(attempt work.Attempt) error {
	if attempt.Outcome != work.OutcomeSubmitted || attempt.Result == nil || attempt.Result.Text != "done" {
		return fmt.Errorf("expected submitted result 'done', got %s with result %+v", attempt.Outcome, attempt.Result)
	}
	return nil
}

func TestF2SeriesRejectsClosedAttemptsWithTheWrongResult(t *testing.T) {
	for _, attempt := range []work.Attempt{
		{Outcome: work.OutcomeFailed},
		{Outcome: work.OutcomeSubmitted, Result: &work.Result{Text: "other result"}},
	} {
		if err := checkF2Final(attempt); err == nil {
			t.Errorf("the series accepted the wrong terminal result: %+v", attempt)
		}
	}
	if err := checkF2Final(work.Attempt{Outcome: work.OutcomeSubmitted, Result: &work.Result{Text: "done"}}); err != nil {
		t.Fatal(err)
	}
}

// TestF2SeriesFortyBatchesOverRealHTTP is the series of design fix C: 40 batches of four changes every 251 ms, two changes in each of two
// works, with four slow cancels in the reconciliation before the first batch and four more in the middle.
func TestF2SeriesFortyBatchesOverRealHTTP(t *testing.T) {
	if testing.Short() {
		t.Skip("the series takes about 15 s")
	}
	runF2Series(t, 2, 2, 40, 0, false, true, true)
}

// TestF2ControlWithoutSafetyPasses is the diagnostic control of the series: the same batches with no reconciliation pass and no stops, so
// the measured time is that of the point signals alone. It logs the bound and does not assert it.
func TestF2ControlWithoutSafetyPasses(t *testing.T) {
	if testing.Short() {
		t.Skip("the series takes about 15 s")
	}
	runF2Series(t, 2, 2, 40, 0, false, false, false)
}

// TestF2SeriesFourWorksWithContinuousReconciliation repeats the series over four works, one change each per batch, with the
// reconciliation pass running every 5 s beside the batches.
func TestF2SeriesFourWorksWithContinuousReconciliation(t *testing.T) {
	if testing.Short() {
		t.Skip("the series takes about 15 s")
	}
	runF2Series(t, 4, 1, 40, 0, true, true, true)
}

func TestF2SeriesOneWorkWith512OpenRuns(t *testing.T) {
	if testing.Short() {
		t.Skip("the series includes 512 real open attempts")
	}
	runF2Series(t, 1, 2, 40, 512, true, true, true)
}

func TestF2ReadySignalWaitsForLocalExecuteAck(t *testing.T) {
	r := newF2Rig(t)
	r.core.setStatusDelay(100 * time.Millisecond)
	const workID, item = "ack-work", "item"
	r.work(workID, item)
	if _, err := testSchedule(r.store).Execute(r.ctx, workruntime.ScheduleRequest{WorkID: workID, Origin: threadcore.OriginSystem}); err != nil {
		t.Fatal(err)
	}
	exec := r.execs(workID)[item]
	if exec == "" {
		t.Fatal("schedule did not create an execute request")
	}
	const run = "awaiting-ack"
	r.core.register(exec, run)
	if err := r.store.RecordRunID(r.ctx, exec, run); err != nil {
		t.Fatal(err)
	}
	r.watch()
	f2WaitFor(t, 3*time.Second, "initial observation of an unacknowledged run", func() bool { return r.core.waits.Load() >= 2 })
	r.core.commit(exec, workbridgev1.StatusSucceeded)
	f2WaitFor(t, 3*time.Second, "point waiting for the local execute ACK", func() bool { return r.counter.pointWaitsForAck(exec) })
	if r.core.statusCallsOf(exec) != 0 || !r.isOpen(workID, exec) {
		t.Fatal("the point read or applied the result before the execute ACK")
	}
	r.deliver()
	var applied time.Time
	f2WaitFor(t, 5*time.Second, "the already waiting point to apply after ACK", func() bool {
		results, _ := r.counter.resultTimings()
		applied = results[exec]
		return !applied.IsZero()
	})
	if err := checkF2Final(r.load(workID).Attempts[0]); err != nil {
		t.Fatal(err)
	}
	ack := r.acked[exec]
	if ack.IsZero() || applied.Before(ack) {
		t.Fatalf("execute ACK %v, result applied %v", ack, applied)
	}
	elapsed := applied.Sub(ack)
	t.Logf("waiting point (local execute ACK to store): n=1 p50=%v p95=%v max=%v", elapsed, elapsed, elapsed)
	// The pilot latency profile uses a healthy local stack (fix.md:75).
	if !raceEnabled && elapsed >= time.Second {
		t.Errorf("the already waiting point took %v after execute ACK, want less than 1s", elapsed)
	}
}
