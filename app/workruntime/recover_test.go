package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestRecoverDeliversPendingExecuteOnceAfterCrash checks that a crash between the commit of a schedule
// and its start delivers the execute request once after a restart, and that a second recovery starts
// nothing again.
func TestRecoverDeliversPendingExecuteOnceAfterCrash(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	// The process crashes here: the commit is durable, the start is not sent.

	recovery := r.restart()
	res, err := recovery.Execute(context.Background(), []string{testWorkID})
	if err != nil {
		t.Fatalf("recover after the crash: %v", err)
	}
	if res.Delivered != 1 {
		t.Fatalf("recover delivered %d requests, want 1", res.Delivered)
	}
	if got := len(r.exec.started); got != 1 {
		t.Fatalf("the execute request was started %d times, want once", got)
	}
	if pending := r.pending(t); len(pending) != 0 {
		t.Fatalf("outbox after recover: %d requests, want none", len(pending))
	}
	if _, err := r.restart().Execute(context.Background(), []string{testWorkID}); err != nil {
		t.Fatalf("second recover: %v", err)
	}
	if got := len(r.exec.started); got != 1 {
		t.Fatalf("a second recovery started the request again: %d starts", got)
	}
}

// TestRecoverRecordsLostAcceptedRequestAsUnknownEffect checks that an acknowledged request the executor
// no longer knows becomes an unknown effect that waits for a person, and is never started again.
func TestRecoverRecordsLostAcceptedRequestAsUnknownEffect(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	execID := r.execID(t)
	delete(r.exec.known, execID)

	if _, err := r.restart().Execute(context.Background(), []string{testWorkID}); err != nil {
		t.Fatalf("recover: %v", err)
	}
	it := r.item(t, "item-1")
	if it.State != work.ItemWaiting || it.WaitReason != work.WaitExecutor {
		t.Fatalf("item after the lost request: %s/%s, want waiting for the executor", it.State, it.WaitReason)
	}
	if it.FailureReason != reasonLostRequest {
		t.Fatalf("failure reason %q, want %q", it.FailureReason, reasonLostRequest)
	}
	if got := len(r.exec.started); got != 1 {
		t.Fatalf("the lost request was restarted: %d starts", got)
	}
}

// TestRecoverCancelsStoppingItemAgain checks that a stopping item whose cancel was delivered but not
// confirmed is cancelled again by recovery, and that the confirmation stops it.
func TestRecoverCancelsStoppingItemAgain(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if _, err := r.command(t, "stop-1", "owner", threadcore.OriginHuman, work.StopInput{ItemID: "item-1", ActorID: "owner"}); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopping {
		t.Fatalf("item after stop: %s, want stopping", it.State)
	}
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionRunning, workstate.ExecutionCancelled}

	res, err := r.restart().Execute(context.Background(), []string{testWorkID})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if res.Cancelled != 1 {
		t.Fatalf("recover cancelled %d stopping items, want 1", res.Cancelled)
	}
	if got := len(r.exec.cancelled); got != 2 {
		t.Fatalf("cancel calls %d, want the delivered cancel and the recovery cancel", got)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopped {
		t.Fatalf("item after the confirmed cancel: %s, want stopped", it.State)
	}
}
