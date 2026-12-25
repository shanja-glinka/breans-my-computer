package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// stopRunningItem registers the work, delivers the execute of item-1 so that it runs, and stops
// item-1, which leaves its cancel pending in the outbox.
func stopRunningItem(t *testing.T, r *rig) {
	t.Helper()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver the execute: %v", err)
	}
	if _, err := r.command(t, "stop-1", "owner", threadcore.OriginHuman, work.StopInput{ItemID: "item-1", ActorID: "owner"}); err != nil {
		t.Fatalf("stop: %v", err)
	}
}

// TestLateSucceededCancelCompletesStop checks that a cancel answered with succeeded, because the executor
// finished before the cancel arrived, keeps the result as history and completes the stop, so that
// recovery afterwards records nothing and cancels nothing.
func TestLateSucceededCancelCompletesStop(t *testing.T) {
	r := newRig()
	stopRunningItem(t, r)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionSucceeded}

	res, err := r.deliver.Execute(context.Background())
	if err != nil || res.Acked != 1 || len(res.Failed) != 0 {
		t.Fatalf("the cancel pass: acked %d, failed %+v, err %v", res.Acked, res.Failed, err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopped {
		t.Fatalf("item after the late result: %s, want stopped", it.State)
	}
	att := r.st.states[testWorkID].Attempts[0]
	if att.Result == nil || att.Result.Text != "finished before the cancel" {
		t.Fatalf("the late result is not kept as history: %+v", att.Result)
	}

	cancelled, applies := len(r.exec.cancelled), r.st.applies
	if _, err := r.restart().Execute(context.Background(), []string{testWorkID}); err != nil {
		t.Fatalf("recover after the stop completed: %v", err)
	}
	if len(r.exec.cancelled) != cancelled || r.st.applies != applies {
		t.Fatalf("recovery repeated work after the stop completed: cancels %d, writes %d", len(r.exec.cancelled)-cancelled, r.st.applies-applies)
	}
}

// TestReportRecordedOnceAcrossDeliverAndRecover checks that one final report, recorded by Deliver and then
// offered again through the recovery path, is a replay of the same receipt: the origin does not depend on
// the path that delivers the report, so there is no fingerprint mismatch.
func TestReportRecordedOnceAcrossDeliverAndRecover(t *testing.T) {
	r := newRig()
	stopRunningItem(t, r)
	execID := r.execID(t)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionSucceeded}
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver the cancel: %v", err)
	}

	report := workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionSucceeded, Result: "finished before the cancel"}
	if err := recordReport(context.Background(), r.results, testWorkID, report); err != nil {
		t.Fatalf("the same report through recovery: %v", err)
	}
	out, err := r.results.Execute(context.Background(), ResultRequest{WorkID: testWorkID, Report: report})
	if err != nil || !out.Receipt.Replayed {
		t.Fatalf("the repeated report: replayed=%v err=%v, want the stored receipt", out.Receipt.Replayed, err)
	}
}

// TestRecoverKeepsCancelOfAnotherRequestForRetry checks that a cancel answered for another execution request is a
// failed executor call: nothing is recorded, the item stays stopping, and the call is kept for the next pass.
func TestRecoverKeepsCancelOfAnotherRequestForRetry(t *testing.T) {
	r := newRig()
	stopRunningItem(t, r)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionRunning}
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver the cancel: %v", err)
	}
	r.exec.cancelForeignID = "someone-else"

	applies := r.st.applies
	res, err := r.restart().Execute(context.Background(), []string{testWorkID})
	if err != nil {
		t.Fatalf("recover returned an error for a remote mismatch: %v", err)
	}
	if len(res.Retry) != 1 {
		t.Fatalf("retry %+v, want the mismatched cancel kept for the next pass", res.Retry)
	}
	if r.st.applies != applies {
		t.Fatal("the mismatched cancel answer was recorded")
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopping {
		t.Fatalf("item after the mismatched answer: %s, want still stopping", it.State)
	}
}
