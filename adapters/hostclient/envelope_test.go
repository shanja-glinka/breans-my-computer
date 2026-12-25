package hostclient

import (
	"reflect"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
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
