package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestRegisterWritesOneRegisterRequestAndReplayWritesNone checks that a new registration queues exactly one
// register request of its work, and that repeating the same configuration queues no further request.
func TestRegisterWritesOneRegisterRequestAndReplayWritesNone(t *testing.T) {
	r := newRig()
	req := RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: testWork()}
	res, err := r.reg.Execute(context.Background(), req)
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("register: applied=%v err=%v", res.Receipt.Applied, err)
	}
	pending := r.pending(t)
	if len(pending) != 1 || pending[0].Outgoing.Kind != outgoingRegister || pending[0].WorkID != testWorkID {
		t.Fatalf("outbox after the registration: %+v, want one register request of %s", pending, testWorkID)
	}
	if _, err := r.reg.Execute(context.Background(), req); err != nil {
		t.Fatalf("replay of the registration: %v", err)
	}
	again := req
	again.CommandID = "register-2"
	if _, err := r.reg.Execute(context.Background(), again); err != nil {
		t.Fatalf("the same configuration under another command: %v", err)
	}
	if got := len(r.pending(t)); got != 1 {
		t.Fatalf("outbox after two repeats: %d requests, want the one register request", got)
	}
}

// TestAttemptWaitsForTheRegistrationOfItsWork checks that an attempt written after a registration is not
// started while the registrar does not confirm the work: the failed register request holds the execute of
// the same work, and the next pass confirms the registration and then starts the attempt once.
func TestAttemptWaitsForTheRegistrationOfItsWork(t *testing.T) {
	r := newRig()
	if _, err := r.reg.Execute(context.Background(), RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: testWork()}); err != nil {
		t.Fatalf("register: %v", err)
	}
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	execID := r.execID(t)
	r.registrar.failures = 1

	first, err := r.deliver.Execute(context.Background())
	if err != nil {
		t.Fatalf("the failing pass returned an error: %v", err)
	}
	if first.Acked != 0 || len(first.Failed) != 1 || first.Failed[0].WorkID != testWorkID || first.Failed[0].Err == "" {
		t.Fatalf("the pass acked %d and failed %+v, want the registration failed and nothing acked", first.Acked, first.Failed)
	}
	if got := r.exec.started; len(got) != 0 {
		t.Fatalf("an attempt started before its registration was confirmed: %v", got)
	}
	if pending := r.pending(t); len(pending) != 2 {
		t.Fatalf("outbox after the failed registration: %d requests, want the register and the execute", len(pending))
	}

	second, err := r.deliver.Execute(context.Background())
	if err != nil || second.Acked != 2 || len(second.Failed) != 0 {
		t.Fatalf("the retried pass: acked %d, failed %+v, err %v; want the register and the execute acked", second.Acked, second.Failed, err)
	}
	if got := r.exec.started; len(got) != 1 || got[0] != execID {
		t.Fatalf("start calls %v, want the attempt %s once", got, execID)
	}
	if got := r.registrar.registered; len(got) != 1 || got[0] != testWorkID {
		t.Fatalf("registered works %v, want %s once", got, testWorkID)
	}
}

// TestFinalRegisterRefusalFailsOpenAttemptsAndAcksRegister checks that a final refusal of the registration fails
// the open attempt of its work with the refusal code, acknowledges the register request, and never starts the
// execute request of the failed attempt.
func TestFinalRegisterRefusalFailsOpenAttemptsAndAcksRegister(t *testing.T) {
	r := newRig()
	if _, err := r.reg.Execute(context.Background(), RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: testWork()}); err != nil {
		t.Fatalf("register: %v", err)
	}
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	execID := r.execID(t)
	r.registrar.refuse = "forbidden"

	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 0 || res.Acked != 2 {
		t.Fatalf("the refused pass: acked %d, failed %+v, err %v; want the register and the execute acknowledged", res.Acked, res.Failed, err)
	}
	if got := r.exec.started; len(got) != 0 {
		t.Fatalf("the attempt of a refused registration was started: %v", got)
	}
	if pending := r.pending(t); len(pending) != 0 {
		t.Fatalf("outbox after the refused pass: %d requests, want none", len(pending))
	}
	var attempt *work.Attempt
	for i := range r.st.states[testWorkID].Attempts {
		if a := &r.st.states[testWorkID].Attempts[i]; a.ExecutionRequestID == execID {
			attempt = a
		}
	}
	if attempt == nil || attempt.Outcome != work.OutcomeFailed {
		t.Fatalf("attempt %s after the refusal: %+v, want failed", execID, attempt)
	}
	if it := r.item(t, "item-1"); it.FailureReason != "forbidden" {
		t.Fatalf("failure reason %q, want the refusal code", it.FailureReason)
	}
}
