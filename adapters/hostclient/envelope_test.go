package hostclient

import (
	"reflect"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

func TestEnvelopeCarriesTheExecutionOfTheHandout(t *testing.T) {
	cand := testCandidate(t)
	in := hostv1.DispatchEnvelope{AttemptID: "attempt-1", Discussion: &hostv1.DiscussionHandout{
		Fence: cand.Grant.Fence, Execution: cand.Execution,
		Grant: hostv1.CandidateGrant{GrantID: "grant-cand-1", ActionKey: ports.CandidateAction, ExpiresAt: testExpiry()},
	}}
	h := Envelope(in).Discussion
	if h == nil || !reflect.DeepEqual(h.Execution, cand.Execution) {
		t.Fatalf("handout execution = %+v, want %+v", h, cand.Execution)
	}
}

// The marks beside the ids of a Work attempt decide what the turn may use: without them the skills of the owner and the help of the
// computer are refused, though Core has granted both.
func TestEnvelopeKeepsTheMarksOfAWorkAttempt(t *testing.T) {
	want := workskillv1.AttemptRef{WorkID: "w-1", ExecutionRequestID: "e-1", Personal: true, Lead: true}
	got := Envelope(hostv1.DispatchEnvelope{AttemptID: "attempt-1", WorkAttempt: &want}).Payload.WorkAttempt
	if got == nil || *got != want || got == &want {
		t.Fatalf("work attempt = %+v, want a copy of %+v", got, want)
	}
}
