package workruntime

import (
	"context"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestProviderLimitReportHoldsTheWorkWithoutSpendingAnAttempt is OQ-34 at the local core: a failed report whose reason is
// the provider limit holds the work until the reset the reason names and spends no attempt; the turn of a member may have
// changed the folder, so it waits for the owner's reconciliation instead of a retry. The same report delivered again is a
// replay that counts nothing, and nothing is scheduled before the reset, also after a restart of the delivery.
func TestProviderLimitReportHoldsTheWorkWithoutSpendingAnAttempt(t *testing.T) {
	r := newRig()
	clock := &stepClock{now: time.Date(2026, 11, 5, 15, 0, 0, 0, time.UTC)}
	r.results.WithClock(clock)
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	execID := r.execID(t)
	const reason = "provider_limit:2026-11-05T15:40:00Z"
	req := ResultRequest{WorkID: testWorkID, Report: workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionFailed, Reason: reason}}
	first, err := r.results.Execute(context.Background(), req)
	if err != nil || !first.Recorded || !first.Receipt.Applied {
		t.Fatalf("the limit: recorded=%v applied=%v err=%v", first.Recorded, first.Receipt.Applied, err)
	}
	it := r.item(t, "item-1")
	if it.State != work.ItemWaiting || it.WaitReason != work.WaitExecutor || it.Attempts != 0 || it.FailureReason != reason {
		t.Fatalf("item after the limit = %+v, want waiting for the reconciliation without a spent attempt", it)
	}
	st := r.st.states[testWorkID]
	reset := time.Date(2026, 11, 5, 15, 40, 0, 0, time.UTC).UnixMilli()
	if st.Hold == nil || st.Hold.Reason != work.WorkHoldProviderLimit || st.Hold.UntilMs != reset {
		t.Fatalf("hold = %+v, want provider_limit until the reset %d", st.Hold, reset)
	}
	if a := r.attemptOf(t, execID); a.Outcome != work.OutcomeUnknownEffect || a.FailureReason != reason {
		t.Fatalf("attempt = %+v", a)
	}
	clock.now = clock.now.Add(time.Minute)
	second, err := r.results.Execute(context.Background(), req)
	if err != nil || !second.Receipt.Replayed {
		t.Fatalf("the repeated report: replayed=%v err=%v", second.Receipt.Replayed, err)
	}
	if it := r.item(t, "item-1"); it.Attempts != 0 {
		t.Fatalf("the repeated report spent an attempt: %+v", it)
	}
	_ = r.restart()
	if res := r.schedule(t); len(r.st.states[testWorkID].Attempts) != 1 {
		t.Fatalf("a held work scheduled after the restart: %+v", res)
	}
}

// TestIdleProviderLimitReportLeavesNothingToDecide (IMPL-129): with the proof of the host that the turn did nothing the item is ready again under the
// hold, and the proof is not kept in the reason the owner reads.
func TestIdleProviderLimitReportLeavesNothingToDecide(t *testing.T) {
	r := newRig()
	r.results.WithClock(&stepClock{now: time.Date(2026, 11, 5, 15, 0, 0, 0, time.UTC)})
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	execID := r.execID(t)
	const reason = "provider_limit:2026-11-05T15:40:00Z"
	req := ResultRequest{WorkID: testWorkID, Report: workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionFailed, Reason: workbridgev1.IdleProviderLimit(reason)}}
	for range 2 {
		if _, err := r.results.Execute(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	it := r.item(t, "item-1")
	hold := r.st.states[testWorkID].Hold
	if it.State != work.ItemReady || it.Attempts != 0 || it.FailureReason != reason || hold == nil || hold.UntilMs != time.Date(2026, 11, 5, 15, 40, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("item %+v hold %+v, want ready under the hold until the reset", it, hold)
	}
	if a := r.attemptOf(t, execID); a.Outcome != work.OutcomeLimited || a.FailureReason != reason {
		t.Fatalf("attempt = %+v", a)
	}
}

// TestProviderLimitReportConfirmsARequestedStop checks that a terminal provider-limit report still confirms an owner stop.
func TestProviderLimitReportConfirmsARequestedStop(t *testing.T) {
	r := newRig()
	stopRunningItem(t, r)
	execID := r.execID(t)
	r.results.WithClock(&stepClock{now: time.Date(2026, 11, 5, 15, 0, 0, 0, time.UTC)})
	reason := "provider_limit:2026-11-05T15:40:00Z"
	out, err := r.results.Execute(context.Background(), ResultRequest{
		WorkID: testWorkID,
		Report: workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionFailed, Reason: reason},
	})
	if err != nil || !out.Receipt.Applied {
		t.Fatalf("provider-limit report: applied=%v err=%v", out.Receipt.Applied, err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopped {
		t.Fatalf("item after terminal provider-limit report: %s, want stopped", it.State)
	}
	if attempt := r.attemptOf(t, execID); attempt.Outcome != work.OutcomeCancelled || attempt.FailureReason != reason {
		t.Fatalf("attempt after terminal provider-limit report: %+v, want confirmed cancellation with the provider-limit reason", attempt)
	}
}

// TestProviderLimitWithoutAClockFailsAsBefore: a recorder without the time of the host cannot hold the work, so the limit
// fails the attempt as every failure does, which is the behavior of before and never a hold without an end.
func TestProviderLimitWithoutAClockFailsAsBefore(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	execID := r.execID(t)
	rep := workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionFailed, Reason: "provider_limit"}
	if _, err := r.results.Execute(context.Background(), ResultRequest{WorkID: testWorkID, Report: rep}); err != nil {
		t.Fatalf("the limit: %v", err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemReady || it.Attempts != 1 || r.st.states[testWorkID].Hold != nil {
		t.Fatalf("item = %+v hold %+v, want the failure of before", it, r.st.states[testWorkID].Hold)
	}
}
