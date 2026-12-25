package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// reconcileOnce runs one reconciliation pass over testWork, as the periodic loop does, and fails the test on error.
func (r *rig) reconcileOnce(t *testing.T) ReconcileResult {
	t.Helper()
	res, err := NewReconcile(r.st, r.box, r.exec, r.results).Execute(context.Background(), []string{testWorkID})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	return res
}

// startRunning registers testWork, accepts and schedules item-1, and delivers its execute: the executor accepts it
// and reports it running. It returns the execution request.
func startRunning(t *testing.T, r *rig) string {
	t.Helper()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	execID := r.execID(t)
	if got := r.exec.known[execID].Status; got != workstate.ExecutionRunning {
		t.Fatalf("executor status after the start: %s, want running", got)
	}
	return execID
}

// TestReconcileCompletesTheRunOfItsItem checks the register, submit, running and succeeded path: the terminal status
// found by reconciliation records the result, and the item is submitted with it.
func TestReconcileCompletesTheRunOfItsItem(t *testing.T) {
	r := newRig()
	execID := startRunning(t, r)
	r.exec.known[execID] = workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionSucceeded, Result: "done"}

	if res := r.reconcileOnce(t); res.Checked != 1 {
		t.Fatalf("reconcile checked %d attempts, want the one accepted attempt", res.Checked)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemSubmitted {
		t.Fatalf("item after the succeeded status: %s, want submitted", it.State)
	}
	att := r.st.states[testWorkID].Attempts[0]
	if att.Result == nil || att.Result.Text != "done" {
		t.Fatalf("attempt result after the succeeded status: %+v, want the text of the run", att.Result)
	}
	if res := r.reconcileOnce(t); res.Checked != 0 {
		t.Fatalf("reconcile checked %d attempts after the result, want none: the attempt is no longer open", res.Checked)
	}
}

// TestReconcileChangesNothingForANonTerminalStatus checks that a pending or running answer leaves the work as it is.
func TestReconcileChangesNothingForANonTerminalStatus(t *testing.T) {
	r := newRig()
	execID := startRunning(t, r)
	before := r.item(t, "item-1")
	for _, status := range []workstate.ExecutionStatus{workstate.ExecutionRunning, workstate.ExecutionPending} {
		r.exec.known[execID] = workstate.ExecutionReport{ExecutionRequestID: execID, Status: status}
		if res := r.reconcileOnce(t); res.Checked != 1 {
			t.Fatalf("status %s: reconcile checked %d attempts, want one", status, res.Checked)
		}
		if after := r.item(t, "item-1"); after.State != before.State || after.Revision != before.Revision {
			t.Fatalf("status %s changed the item: %s/%d, was %s/%d", status, after.State, after.Revision, before.State, before.Revision)
		}
	}
}

// TestReconcileLeavesAnUnacceptedAttemptAlone checks that an attempt whose execute is still unacknowledged is not
// asked for its status: the executor has not accepted it, so no status is known for it.
func TestReconcileLeavesAnUnacceptedAttemptAlone(t *testing.T) {
	r := newRig()
	scheduleNotAccepted(t, r)
	if res := r.reconcileOnce(t); res.Checked != 0 {
		t.Fatalf("reconcile checked %d attempts, want none: the execute is pending", res.Checked)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemRunning {
		t.Fatalf("item after reconcile of an unaccepted attempt: %s, want running", it.State)
	}
}

// TestRequestedStopCompletesWhenStatusIsCancelled checks the stop path of an accepted run: the cancel that the outbox
// delivers answers running, reconciliation cancels again and answers running, and a later cancelled answer confirms
// the stop.
func TestRequestedStopCompletesWhenStatusIsCancelled(t *testing.T) {
	r := newRig()
	startRunning(t, r)
	stopItemOne(t, r)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionRunning, workstate.ExecutionRunning, workstate.ExecutionCancelled}
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver the cancel: %v", err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopping {
		t.Fatalf("item after the running cancel answer: %s, want stopping", it.State)
	}

	if res := r.reconcileOnce(t); res.Checked != 1 || res.Cancelled != 1 {
		t.Fatalf("reconcile: checked %d, cancelled %d; want the stopping attempt cancelled once", res.Checked, res.Cancelled)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopping {
		t.Fatalf("item after the running answer: %s, want stopping", it.State)
	}

	r.reconcileOnce(t)
	if it := r.item(t, "item-1"); it.State != work.ItemStopped {
		t.Fatalf("item after the cancelled answer: %s, want stopped", it.State)
	}
}

// TestRestartResumesReconciliation checks that a process that restarts while an accepted run is open asks its status
// and records the terminal answer.
func TestRestartResumesReconciliation(t *testing.T) {
	r := newRig()
	execID := startRunning(t, r)
	r.exec.known[execID] = workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionSucceeded, Result: "after restart"}

	res, err := r.restart().Execute(context.Background(), []string{testWorkID})
	if err != nil {
		t.Fatalf("recover after restart: %v", err)
	}
	if res.Checked != 1 {
		t.Fatalf("recover checked %d attempts, want the accepted one", res.Checked)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemSubmitted {
		t.Fatalf("item after the restart: %s, want submitted", it.State)
	}
}

// TestRecoverReconcilesAcceptedAttemptOfHeldWork checks that an accepted attempt is reconciled even when its work
// holds an unacknowledged request: item-1 runs and item-2's submit stays pending, which holds the work.
func TestRecoverReconcilesAcceptedAttemptOfHeldWork(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver item-1: %v", err)
	}
	execA := r.execID(t)
	if _, err := r.command(t, "accept-2", "human", threadcore.OriginHuman, work.AcceptMessageInput{ItemID: "item-2", MessageID: "msg-2", AuthorID: "human", Text: "second", AddressedTo: "bob"}); err != nil {
		t.Fatalf("accept item-2: %v", err)
	}
	r.schedule(t)
	execB := r.execID(t)
	r.exec.failStart[execB] = 1000
	r.exec.known[execA] = workstate.ExecutionReport{ExecutionRequestID: execA, Status: workstate.ExecutionSucceeded, Result: "item-1 done"}

	res, err := r.restart().Execute(context.Background(), []string{testWorkID})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != execB {
		t.Fatalf("failed %+v, want item-2's pending submit", res.Failed)
	}
	if res.Checked != 1 {
		t.Fatalf("recover checked %d attempts, want item-1's accepted attempt in the held work", res.Checked)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemSubmitted {
		t.Fatalf("item-1 in the held work: %s, want submitted", it.State)
	}
	if it := r.item(t, "item-2"); it.State != work.ItemRunning {
		t.Fatalf("item-2 in the held work: %s, want running until its submit is accepted", it.State)
	}
}

// TestReconcileCancelsAcceptedStopBehindBlockedSibling checks B3-17: reconciliation cancels the accepted attempt of a
// stopping item by itself, although another execute of its work stays pending. Since IMPL-067 F-006 the pending sibling
// holds only its own chain, so the delivery sends the cancel behind it too; the executor answers it running, the item
// stays stopping, and reconciliation cancels the attempt again until the cancel is confirmed.
func TestReconcileCancelsAcceptedStopBehindBlockedSibling(t *testing.T) {
	r := newRig()
	execA := startRunning(t, r)
	if _, err := r.command(t, "accept-2", "human", threadcore.OriginHuman, work.AcceptMessageInput{ItemID: "item-2", MessageID: "msg-2", AuthorID: "human", Text: "second", AddressedTo: "bob"}); err != nil {
		t.Fatalf("accept item-2: %v", err)
	}
	r.schedule(t)
	execB := r.execID(t)
	r.exec.notAccepted[execB] = 1000
	if res, err := r.deliver.Execute(context.Background()); err != nil || len(res.Failed) != 1 {
		t.Fatalf("the sibling execute was not held: failed %+v, err %v", res.Failed, err)
	}
	stopItemOne(t, r)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionRunning, workstate.ExecutionRunning, workstate.ExecutionCancelled}
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver with the sibling held: %v", err)
	}
	if got := r.exec.cancelled; len(got) != 1 || got[0] != execA {
		t.Fatalf("delivery sent %v behind the held sibling, want the cancel of %q", got, execA)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopping {
		t.Fatalf("item after the running answer of the delivery: %s, want stopping", it.State)
	}
	r.exec.cancelled = nil

	if res := r.reconcileOnce(t); res.Cancelled != 1 {
		t.Fatalf("reconcile cancelled %d attempts, want the accepted stopping one", res.Cancelled)
	}
	if got := r.exec.cancelled; len(got) != 1 || got[0] != execA {
		t.Fatalf("cancel calls %v, want one cancel of %q", got, execA)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopping {
		t.Fatalf("item after the running answer: %s, want stopping", it.State)
	}

	r.reconcileOnce(t)
	if it := r.item(t, "item-1"); it.State != work.ItemStopped {
		t.Fatalf("item after the cancelled answer: %s, want stopped", it.State)
	}
	if it := r.item(t, "item-2"); it.State != work.ItemRunning {
		t.Fatalf("sibling item: %s, want running until its submit is accepted", it.State)
	}
}

// TestUnknownEffectOfStoppingAttemptDoesNotConfirmStop checks B3-21: an unknown effect of a stopping attempt neither
// stops the item nor closes the attempt. Reconciliation keeps asking, and the later terminal answer completes the stop.
func TestUnknownEffectOfStoppingAttemptDoesNotConfirmStop(t *testing.T) {
	r := newRig()
	startRunning(t, r)
	stopItemOne(t, r)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionRunning, workstate.ExecutionUnknownEffect, workstate.ExecutionCancelled}
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver the cancel: %v", err)
	}

	r.reconcileOnce(t)
	if it := r.item(t, "item-1"); it.State != work.ItemStopping {
		t.Fatalf("item after an unknown effect: %s, want stopping: the unknown effect does not confirm the stop", it.State)
	}
	if it := r.item(t, "item-1"); it.WaitReason != work.WaitExecutor {
		t.Fatalf("item after an unknown effect waits for %q, want the executor (owner reconciliation)", it.WaitReason)
	}
	if att := r.st.states[testWorkID].Attempts[0]; att.Outcome != work.OutcomeUnknownEffect {
		t.Fatalf("attempt after an unknown effect: %q, want unknown_effect while the cancel keeps being asked", att.Outcome)
	}

	r.reconcileOnce(t)
	if it := r.item(t, "item-1"); it.State != work.ItemStopped {
		t.Fatalf("item after the terminal cancelled answer: %s, want stopped", it.State)
	}
}

// TestRemoteFailureIsKeptForRetry checks B3-22 at the runtime level: a failed executor call during reconciliation or
// recovery is returned in Retry with no error, nothing is recorded, and the next pass asks again and records the answer.
func TestRemoteFailureIsKeptForRetry(t *testing.T) {
	r := newRig()
	execID := startRunning(t, r)
	r.exec.known[execID] = workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionSucceeded, Result: "done"}
	r.exec.failStatus = 1

	res, err := NewReconcile(r.st, r.box, r.exec, r.results).Execute(context.Background(), []string{testWorkID})
	if err != nil {
		t.Fatalf("reconcile returned an error for a remote failure: %v", err)
	}
	if len(res.Retry) != 1 || res.Retry[0].ExecutionRequestID != execID {
		t.Fatalf("retry %+v, want the failed status of the accepted attempt", res.Retry)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemRunning {
		t.Fatalf("item after the failed call: %s, want running", it.State)
	}

	if res := r.reconcileOnce(t); len(res.Retry) != 0 {
		t.Fatalf("the next pass kept a failure: %+v", res.Retry)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemSubmitted {
		t.Fatalf("item after the next pass: %s, want submitted", it.State)
	}
}

// TestRecoverKeepsRemoteFailureForRetry checks B3-22 for recovery: an accepted attempt whose status call fails on
// restart is kept in Retry, and Recover still returns without an error.
func TestRecoverKeepsRemoteFailureForRetry(t *testing.T) {
	r := newRig()
	execID := startRunning(t, r)
	r.exec.known[execID] = workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionSucceeded, Result: "after restart"}
	r.exec.failStatus = 1

	res, err := r.restart().Execute(context.Background(), []string{testWorkID})
	if err != nil {
		t.Fatalf("recover returned an error for a remote failure: %v", err)
	}
	if len(res.Retry) != 1 {
		t.Fatalf("retry %+v, want the failed status kept", res.Retry)
	}
	if res := r.reconcileOnce(t); len(res.Retry) != 0 || res.Checked != 1 {
		t.Fatalf("next pass: retry %+v, checked %d", res.Retry, res.Checked)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemSubmitted {
		t.Fatalf("item after the retry: %s, want submitted", it.State)
	}
}

// TestChangingUncertaintyReasonsNeverStopReconciliation checks B3-24: a stopping attempt observed as an unknown
// effect first with outcome_unknown, then with reconciliation_required, records both observations without a receipt
// conflict, survives a restart, and a later confirmed cancel completes the stop.
func TestChangingUncertaintyReasonsNeverStopReconciliation(t *testing.T) {
	r := newRig()
	startRunning(t, r)
	stopItemOne(t, r)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionRunning, workstate.ExecutionUnknownEffect, workstate.ExecutionUnknownEffect, workstate.ExecutionCancelled}
	r.exec.cancelReasons = []string{"", "outcome_unknown", "reconciliation_required", ""}
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver the cancel: %v", err)
	}
	r.reconcileOnce(t)
	if att := r.st.states[testWorkID].Attempts[0]; att.Outcome != work.OutcomeUnknownEffect {
		t.Fatalf("attempt after the first uncertainty: %q, want unknown_effect", att.Outcome)
	}
	if _, err := r.restart().Execute(context.Background(), []string{testWorkID}); err != nil {
		t.Fatalf("recover after the second uncertainty reason: %v", err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopping {
		t.Fatalf("item after the second uncertainty: %s, want stopping", it.State)
	}
	r.reconcileOnce(t)
	if it := r.item(t, "item-1"); it.State != work.ItemStopped {
		t.Fatalf("item after the confirmed cancel: %s, want stopped", it.State)
	}
}
