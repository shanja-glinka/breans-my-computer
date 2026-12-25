package workruntime

import (
	"context"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestDeliverReportsDeliveredOnceForTheExecuteItStarts: a pass reports delivered for the execute request it hands to the executor,
// once the executor answers it without holding it and its report is recorded. A later pass hands nothing over again and reports
// nothing, and the stopped attempt of the same pass is only probed. Queued is reported by the schedule that posts the request.
func TestDeliverReportsDeliveredOnceForTheExecuteItStarts(t *testing.T) {
	r := newRig()
	var got []TurnStage
	r.deliver.WithStage(func(_ context.Context, s TurnStage) { got = append(got, s) })
	twoWorksWithStop(t, r)
	for range 2 {
		if _, err := r.deliver.Execute(context.Background()); err != nil {
			t.Fatalf("deliver: %v", err)
		}
	}
	if len(r.exec.startedOut) != 1 {
		t.Fatalf("the executor saw %d starts, want 1", len(r.exec.startedOut))
	}
	if len(got) != 1 || got[0].Surface != "work" || got[0].Route != "work" || got[0].Stage != "delivered" {
		t.Fatalf("stages %+v, want one work/work/delivered stage", got)
	}
	if attrString(got[0], "work_id") == "" || attrString(got[0], "execution_request_id") == "" {
		t.Fatalf("the delivered stage attrs %+v name no work or execution request", got[0].Attrs)
	}
}

type failingDeliveryAck struct {
	*memOutbox
	failID int64
}

func (o *failingDeliveryAck) AckDelivery(ctx context.Context, id int64) (acked, accepted bool, err error) {
	if o.failID == id {
		o.failID = 0
		return false, false, errors.New("ack did not commit")
	}
	return o.memOutbox.AckDelivery(ctx, id)
}

func TestRunningDeliveryReportsOnceAfterAckFailureAndRecovery(t *testing.T) {
	r := newRig()
	_, live := twoWorksWithStop(t, r)
	var got []TurnStage
	observe := func(_ context.Context, s TurnStage) { got = append(got, s) }
	box := &failingDeliveryAck{memOutbox: r.box}
	for _, req := range box.pending {
		if req.Outgoing.ExecutionRequestID == live {
			box.failID = req.ID
			break
		}
	}
	if box.failID == 0 {
		t.Fatal("no pending live execute")
	}
	makeDeliver := func() *Deliver { return NewDeliver(r.st, box, r.registrar, r.exec, r.results).WithStage(observe) }
	_, err := makeDeliver().Execute(t.Context())
	if err == nil || len(got) != 0 || len(r.exec.started) != 1 {
		t.Fatalf("uncommitted ACK: starts %v, stages %v, error %v", r.exec.started, got, err)
	}
	if _, err := NewRecover(r.st, r.exec, makeDeliver(), r.results).Execute(t.Context(), []string{testWorkID}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Stage != "delivered" || len(r.exec.started) != 2 || r.exec.started[0] != r.exec.started[1] {
		t.Fatalf("recovery: starts %v, stages %v", r.exec.started, got)
	}
}

func TestTerminalDeliveryReportsAfterAckFailureWithTheFolderBlocked(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	pending := r.pending(t)
	if len(pending) != 1 {
		t.Fatalf("pending execute requests: %+v", pending)
	}
	r.exec.startStatus, r.exec.startResult = workstate.ExecutionSucceeded, "completed work"
	ctx := t.Context()
	box := &failingDeliveryAck{memOutbox: r.box, failID: pending[0].ID}
	var got []TurnStage
	makeDeliver := func() *Deliver {
		return NewDeliver(r.st, box, r.registrar, r.exec, r.results).WithStage(func(_ context.Context, s TurnStage) { got = append(got, s) })
	}
	_, err := makeDeliver().Execute(ctx)
	if err == nil || len(got) != 0 || !box.accepted[pending[0].ID] {
		t.Fatalf("failed ACK: stages %v, accepted %v, error %v", got, box.accepted, err)
	}
	st, err := r.st.Load(ctx, testWorkID)
	if err != nil || len(st.Attempts) != 1 || st.Attempts[0].Outcome == work.OutcomeOpen {
		t.Fatalf("executor report did not close the attempt: %+v, %v", st.Attempts, err)
	}
	if !st.AttemptNeedsFolder(pending[0].Outgoing.ExecutionRequestID) {
		t.Fatal("regression requires an attempt that uses the folder")
	}
	retry := makeDeliver().WithGate(shutGate{})
	if _, err := NewRecover(r.st, r.exec, retry, r.results).Execute(ctx, []string{testWorkID}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Stage != "delivered" || len(r.exec.started) != 1 || len(r.pending(t)) != 0 {
		t.Fatalf("recovery stages %v with starts %v and pending ACKs %v", got, r.exec.started, r.pending(t))
	}
}
