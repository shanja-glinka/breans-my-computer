package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// TestDeliverDoesNotAckUnacceptedStart checks that a Start answered unknown_request is not acknowledged:
// the request stays pending and its work is held, and the next pass submits the same execution request id.
func TestDeliverDoesNotAckUnacceptedStart(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.exec.startStatus = workstate.ExecutionUnknownRequest
	r.schedule(t)
	execID := r.execID(t)

	first, err := r.deliver.Execute(context.Background())
	if err != nil {
		t.Fatalf("the refused pass: %v", err)
	}
	if first.Acked != 0 || len(first.Failed) != 1 || first.Failed[0].ExecutionRequestID != execID {
		t.Fatalf("the refused pass acked %d and failed %+v, want no ack and the execute failed", first.Acked, first.Failed)
	}
	if pending := r.pending(t); len(pending) != 1 {
		t.Fatalf("outbox after the refused start: %d requests, want the one still pending", len(pending))
	}

	r.exec.startStatus = ""
	second, err := r.deliver.Execute(context.Background())
	if err != nil || second.Acked != 1 {
		t.Fatalf("the retried pass: acked %d, err %v", second.Acked, err)
	}
	if got := r.exec.started; len(got) != 2 || got[0] != execID || got[1] != execID {
		t.Fatalf("start calls %v, want the same execution request id twice", got)
	}
}

// TestDeliverHoldsReportWithUnknownStatus checks that a report whose status the runtime does not know is
// neither acknowledged nor stored as a refusal: it fails its work and stays in the outbox.
func TestDeliverHoldsReportWithUnknownStatus(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.exec.startStatus = workstate.ExecutionStatus("pending_review")
	r.schedule(t)

	applies := r.st.applies
	res, err := r.deliver.Execute(context.Background())
	if err != nil {
		t.Fatalf("the pass: %v", err)
	}
	if res.Acked != 0 || len(res.Failed) != 1 || res.Failed[0].Err == "" {
		t.Fatalf("the pass acked %d and failed %+v, want the report held as a failure", res.Acked, res.Failed)
	}
	if r.st.applies != applies {
		t.Fatal("a report of unknown status reached the store")
	}
	if pending := r.pending(t); len(pending) != 1 {
		t.Fatalf("outbox: %d requests, want the report still pending", len(pending))
	}
}

// TestDeliverAcksStoredRefusal checks that a report the work refuses is stored as a refusal receipt and its
// request is acknowledged, because repeating it would answer the same refusal every time.
func TestDeliverAcksStoredRefusal(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.exec.startStatus = workstate.ExecutionSucceeded
	r.exec.startResult = ""
	r.schedule(t)
	execID := r.execID(t)

	res, err := r.deliver.Execute(context.Background())
	if err != nil || res.Acked != 1 || len(res.Failed) != 0 {
		t.Fatalf("the pass: acked %d, failed %+v, err %v; want the refused report acknowledged", res.Acked, res.Failed, err)
	}
	if pending := r.pending(t); len(pending) != 0 {
		t.Fatalf("outbox: %d requests, want none", len(pending))
	}
	rec, ok := r.st.receipts[receiptKey(testWorkID, "result:"+execID+":succeeded")]
	if !ok || rec.Applied || rec.Refusal != "invalid" {
		t.Fatalf("the refusal is not stored as a receipt: %+v", rec)
	}
}

// TestDeliverHandsExecutorTheWorkOfEachRequest checks that the executor sees the work of every execute request
// it starts, because the outbox request carries it from the transition that wrote it.
func TestDeliverHandsExecutorTheWorkOfEachRequest(t *testing.T) {
	r := newRig()
	w1Exec, w2Exec := twoWorksWithStop(t, r)
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if len(r.exec.startedOut) != 1 {
		t.Fatalf("the executor saw %d starts, want work-2's execute: work-1's stopped execute is probed, not started", len(r.exec.startedOut))
	}
	want := map[string]string{w1Exec: testWorkID, w2Exec: "work-2"}
	for _, out := range r.exec.startedOut {
		if got := want[out.ExecutionRequestID]; got == "" || out.WorkID != got {
			t.Fatalf("the executor saw request %q of work %q, want work %q", out.ExecutionRequestID, out.WorkID, got)
		}
	}
}
