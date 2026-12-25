package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestDeliverAcksOnlyAfterStartAndRetriesWithSameID checks that a failed Start is reported by the pass and
// leaves the request in the outbox, and that the next pass submits the same execution request id and
// acknowledges it.
func TestDeliverAcksOnlyAfterStartAndRetriesWithSameID(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	execID := r.execID(t)
	r.exec.failStart[execID] = 1

	first, err := r.deliver.Execute(context.Background())
	if err != nil {
		t.Fatalf("the failing pass returned an error: %v", err)
	}
	if first.Acked != 0 || len(first.Failed) != 1 {
		t.Fatalf("the failing pass acked %d and failed %+v, want no ack and one failure", first.Acked, first.Failed)
	}
	if f := first.Failed[0]; f.WorkID != testWorkID || f.ExecutionRequestID != execID || f.Err == "" {
		t.Fatalf("the failure %+v does not name the request", f)
	}
	if pending := r.pending(t); len(pending) != 1 {
		t.Fatalf("outbox after the failed start: %d requests, want the one still pending", len(pending))
	}

	second, err := r.deliver.Execute(context.Background())
	if err != nil {
		t.Fatalf("the retried pass: %v", err)
	}
	if second.Acked != 1 || len(second.Failed) != 0 {
		t.Fatalf("the retried pass acked %d and failed %+v, want one ack", second.Acked, second.Failed)
	}
	if got := r.exec.started; len(got) != 2 || got[0] != execID || got[1] != execID {
		t.Fatalf("start calls %v, want the same execution request id twice", got)
	}
	if pending := r.pending(t); len(pending) != 0 {
		t.Fatalf("outbox after the retry: %d requests, want none", len(pending))
	}
}

// TestUnknownEffectIsNeverRetriedUntilReconciled checks that an unknown effect holds its item for a
// reconciliation: no schedule starts it again, and only a not_happened finding makes it runnable.
func TestUnknownEffectIsNeverRetriedUntilReconciled(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.exec.startStatus = workstate.ExecutionUnknownEffect
	r.exec.reason = "the send may have happened"
	r.schedule(t)
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	execID := r.execID(t)
	if it := r.item(t, "item-1"); it.State != work.ItemWaiting || it.WaitReason != work.WaitExecutor {
		t.Fatalf("item after the unknown effect: %s/%s, want waiting for the executor", it.State, it.WaitReason)
	}

	r.schedule(t)
	if pending := r.pending(t); len(pending) != 0 {
		t.Fatalf("schedule queued %d requests for a waiting item", len(pending))
	}
	if _, err := r.restart().Execute(context.Background(), []string{testWorkID}); err != nil {
		t.Fatalf("recover: %v", err)
	}
	if got := len(r.exec.started); got != 1 {
		t.Fatalf("the unknown effect was started %d times, want once", got)
	}

	r.exec.startStatus = ""
	res, err := r.command(t, "reconcile-1", "owner", threadcore.OriginHuman, work.ReconcileInput{ItemID: "item-1", ExecutionRequestID: execID, Finding: work.FindingNotHappened})
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("the reconciliation: applied=%v err=%v", res.Receipt.Applied, err)
	}
	r.schedule(t)
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver after the reconciliation: %v", err)
	}
	if got := len(r.exec.started); got != 2 || r.exec.started[1] == execID {
		t.Fatalf("after the reconciliation the start calls are %v, want a new execution request", r.exec.started)
	}
}

// registerWork registers a second work with the configuration of testWork under workID.
func (r *rig) registerWork(t *testing.T, workID string) {
	t.Helper()
	w := testWork()
	w.ID = workID
	res, err := r.reg.Execute(context.Background(), RegisterWorkRequest{CommandID: "register-" + workID, Origin: threadcore.OriginSystem, Work: w})
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("register %s: applied=%v err=%v", workID, res.Receipt.Applied, err)
	}
	r.confirmRegistrations(t)
}

// commandIn sends one command to the work workID.
func (r *rig) commandIn(t *testing.T, workID, commandID, actor string, origin threadcore.Origin, op any) (CommandResult, error) {
	t.Helper()
	return r.cmd.Execute(context.Background(), CommandRequest{WorkID: workID, CommandID: commandID, Actor: actor, Origin: origin, Op: op})
}

// acceptIn opens item-1 of the work workID for alice.
func (r *rig) acceptIn(t *testing.T, workID, commandID, messageID string) {
	t.Helper()
	res, err := r.commandIn(t, workID, commandID, "human", threadcore.OriginHuman, acceptInput(messageID))
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("accept %s in %s: applied=%v err=%v", messageID, workID, res.Receipt.Applied, err)
	}
}

// scheduleIn schedules the ready items of workID and returns the execution request of the newest attempt.
func (r *rig) scheduleIn(t *testing.T, workID string) string {
	t.Helper()
	if _, err := r.sched.Execute(context.Background(), ScheduleRequest{WorkID: workID, Origin: threadcore.OriginSystem}); err != nil {
		t.Fatalf("schedule %s: %v", workID, err)
	}
	attempts := r.st.states[workID].Attempts
	if len(attempts) == 0 {
		t.Fatalf("schedule of %s started no attempt", workID)
	}
	return attempts[len(attempts)-1].ExecutionRequestID
}

// itemIn returns the item of the work workID from the stored state.
func (r *rig) itemIn(t *testing.T, workID, itemID string) work.Item {
	t.Helper()
	it, ok := r.st.states[workID].Item(itemID)
	if !ok {
		t.Fatalf("item %q of %s is missing", itemID, workID)
	}
	return it
}

// countOf returns how many times id occurs in ids.
func countOf(ids []string, id string) int {
	n := 0
	for _, got := range ids {
		if got == id {
			n++
		}
	}
	return n
}

// twoWorksWithStop registers work-1 (testWorkID) and work-2, schedules item-1 of each, and then stops
// item-1 of work-1, which queues a cancel behind its execute. It returns the execution requests of both.
func twoWorksWithStop(t *testing.T, r *rig) (w1Exec, w2Exec string) {
	t.Helper()
	r.register(t)
	r.registerWork(t, "work-2")
	r.acceptIn(t, testWorkID, "accept-1", "msg-1")
	r.acceptIn(t, "work-2", "accept-2", "msg-2")
	w1Exec = r.scheduleIn(t, testWorkID)
	w2Exec = r.scheduleIn(t, "work-2")
	if _, err := r.commandIn(t, testWorkID, "stop-1", "owner", threadcore.OriginHuman, work.StopInput{ItemID: "item-1", ActorID: "owner"}); err != nil {
		t.Fatalf("stop: %v", err)
	}
	return w1Exec, w2Exec
}

// TestDeliverIsolatesFailingWork checks that a request which fails permanently holds back only its own work: the
// stop probe of work-1 is held, so the cancel behind it is not sent, and the request of the other work is delivered
// and acknowledged in the same pass. The execute of a stopping attempt is never started (B3-16), so the probe is the
// request that fails.
func TestDeliverIsolatesFailingWork(t *testing.T) {
	r := newRig()
	w1Exec, w2Exec := twoWorksWithStop(t, r)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionPending}

	res, err := r.deliver.Execute(context.Background())
	if err != nil {
		t.Fatalf("the pass returned an error for a work failure: %v", err)
	}
	if len(res.Failed) != 1 || res.Failed[0].WorkID != testWorkID || res.Failed[0].ExecutionRequestID != w1Exec || res.Failed[0].Err == "" {
		t.Fatalf("failures %+v, want only the probe of work-1", res.Failed)
	}
	if res.Acked != 1 {
		t.Fatalf("acked %d requests, want the one request of work-2", res.Acked)
	}
	if got := r.exec.started; len(got) != 1 || got[0] != w2Exec {
		t.Fatalf("start calls %v, want work-2's execute only: work-1's stopped execute is never started", got)
	}
	if got := r.exec.cancelled; len(got) != 1 || got[0] != w1Exec {
		t.Fatalf("cancel calls %v, want the one probe of work-1 and no cancel behind it", got)
	}
	if pending := r.pending(t); len(pending) != 2 {
		t.Fatalf("outbox has %d requests, want work-1's execute and cancel", len(pending))
	} else {
		for _, p := range pending {
			if p.WorkID != testWorkID {
				t.Fatalf("pending request of %q, want only work-1", p.WorkID)
			}
		}
	}
	if it := r.itemIn(t, "work-2", "item-1"); it.State != work.ItemRunning {
		t.Fatalf("item of work-2 after its acknowledged execute: %s, want running", it.State)
	}
}
