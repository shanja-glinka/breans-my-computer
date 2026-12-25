package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// scheduleNotAccepted accepts item-1, schedules it, and makes the executor answer the start of its execute request
// as not accepted, as Core does for a submit that is pending or waiting for a computer. It returns the execution
// request.
func scheduleNotAccepted(t *testing.T, r *rig) string {
	t.Helper()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	execID := r.execID(t)
	r.exec.notAccepted[execID] = 1000
	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Acked != 0 {
		t.Fatalf("the pending start was not held: acked %d, failed %+v, err %v", res.Acked, res.Failed, err)
	}
	return execID
}

// stopItemOne sends the owner's stop of item-1.
func stopItemOne(t *testing.T, r *rig) {
	t.Helper()
	if _, err := r.command(t, "stop-1", "owner", threadcore.OriginHuman, work.StopInput{ItemID: "item-1", ActorID: "owner"}); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopping {
		t.Fatalf("item after stop: %s, want stopping", it.State)
	}
}

// TestStopOfPendingSubmitCompletesWhenCoreAnswersCancelled checks the B3-01 stop path for a submit that was never
// accepted: the stop of the attempt is answered by the cancel probe, the execute is never started again, and the
// stop completes with the cancelled answer.
func TestStopOfPendingSubmitCompletesWhenCoreAnswersCancelled(t *testing.T) {
	r := newRig()
	scheduleNotAccepted(t, r)
	starts := len(r.exec.started)
	stopItemOne(t, r)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionCancelled}

	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("deliver after the stop: failed %+v, err %v", res.Failed, err)
	}
	if res.Acked != 2 {
		t.Fatalf("acknowledged %d requests, want the probe's execute and the cancel", res.Acked)
	}
	if got := len(r.exec.started); got != starts {
		t.Fatalf("a stopped attempt was started again: %d starts after the stop, %d before", got, starts)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopped {
		t.Fatalf("item after the cancelled answer: %s, want stopped", it.State)
	}
	if pending := r.pending(t); len(pending) != 0 {
		t.Fatalf("outbox after the stop: %d requests, want none", len(pending))
	}
}

// TestStopOfPendingSubmitHoldsWhilePendingAndCompletesLater checks that a probe answered pending does not confirm
// the stop and keeps the execute request in the outbox, and that the next answer completes the stop.
func TestStopOfPendingSubmitHoldsWhilePendingAndCompletesLater(t *testing.T) {
	r := newRig()
	scheduleNotAccepted(t, r)
	stopItemOne(t, r)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionPending}

	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Acked != 0 {
		t.Fatalf("pending probe: acked %d, failed %+v, err %v; want the execute held", res.Acked, res.Failed, err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopping {
		t.Fatalf("item after a pending probe: %s, want stopping", it.State)
	}
	if pending := r.pending(t); len(pending) != 2 {
		t.Fatalf("outbox after a pending probe: %d requests, want the execute and the cancel", len(pending))
	}

	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionCancelled}
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver after the answer: %v", err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopped {
		t.Fatalf("item after the cancelled answer: %s, want stopped", it.State)
	}
}

// TestStopOfUnknownRequestProbeIsHeld checks that a probe the executor answers as an unknown request is not a
// confirmation: the execute stays unacknowledged, the item stays stopping, and the probe is repeated. The executor
// keeps a cancel mark for a request it has not seen, so this answer is not expected.
func TestStopOfUnknownRequestProbeIsHeld(t *testing.T) {
	r := newRig()
	scheduleNotAccepted(t, r)
	starts := len(r.exec.started)
	stopItemOne(t, r)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionUnknownRequest}

	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Acked != 0 {
		t.Fatalf("unknown probe: acked %d, failed %+v, err %v; want the execute held", res.Acked, res.Failed, err)
	}
	if got := len(r.exec.started); got != starts {
		t.Fatalf("a stopped attempt was started again: %d starts, %d before", got, starts)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopping {
		t.Fatalf("item after the unknown probe: %s, want stopping", it.State)
	}
}

// TestProbeRunningAcknowledgesTheAcceptedExecute checks that a probe answered running means the executor accepted
// the request before the stop: the execute is acknowledged, the stop waits for the status, and nothing is recorded.
func TestProbeRunningAcknowledgesTheAcceptedExecute(t *testing.T) {
	r := newRig()
	scheduleNotAccepted(t, r)
	stopItemOne(t, r)
	// The probe answers running, and the cancel that follows in the outbox is answered running as well.
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionRunning, workstate.ExecutionRunning}

	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 0 || res.Acked != 2 {
		t.Fatalf("deliver after a running probe: acked %d, failed %+v, err %v", res.Acked, res.Failed, err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopping {
		t.Fatalf("item after a running probe: %s, want stopping until the status is terminal", it.State)
	}
}

// TestStopAfterLostSubmitIsProbedNotStarted checks the B3-16 rule for a start whose answer was lost: the stop of its
// attempt is answered by a cancel of the same execution request, and the execute is never started again.
func TestStopAfterLostSubmitIsProbedNotStarted(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	execID := r.execID(t)
	r.exec.failStart[execID] = 1000
	if res, err := r.deliver.Execute(context.Background()); err != nil || len(res.Failed) != 1 {
		t.Fatalf("lost start: failed %+v, err %v", res.Failed, err)
	}
	stopItemOne(t, r)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionCancelled}

	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 0 || res.Acked != 2 {
		t.Fatalf("deliver after the stop: acked %d, failed %+v, err %v", res.Acked, res.Failed, err)
	}
	if got := countOf(r.exec.started, execID); got != 1 {
		t.Fatalf("the execute was submitted %d times, want the one lost start only", got)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopped {
		t.Fatalf("item after the probe: %s, want stopped", it.State)
	}
}

// TestStopOfNotAcceptedSubmitIsProbedAfterRestart checks the B3-16 restart case: the executor answered the submit as
// not accepted, the owner stops the item, and the process restarts before any probe. Recovery sends the cancel probe
// for the same request and never starts it.
func TestStopOfNotAcceptedSubmitIsProbedAfterRestart(t *testing.T) {
	r := newRig()
	execID := scheduleNotAccepted(t, r)
	stopItemOne(t, r)
	starts := len(r.exec.started)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionCancelled}

	if _, err := r.restart().Execute(context.Background(), []string{testWorkID}); err != nil {
		t.Fatalf("recover after the stop: %v", err)
	}
	if got := len(r.exec.started); got != starts {
		t.Fatalf("recovery started a stopped request: %d starts, %d before", got, starts)
	}
	if len(r.exec.cancelled) == 0 || r.exec.cancelled[0] != execID {
		t.Fatalf("cancel calls %v, want the probe of %q first", r.exec.cancelled, execID)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopped {
		t.Fatalf("item after the probe: %s, want stopped", it.State)
	}
}
