package hostclient

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/discussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// fakeTransport records one call; it answers with err when set, and otherwise lets reply fill the output.
type fakeTransport struct {
	calls int
	path  string
	route string
	in    any
	err   error
	reply func(in, out any)
}

func (f *fakeTransport) Post(_ context.Context, path, route string, in, out any) error {
	f.calls++
	f.path, f.route, f.in = path, route, in
	if f.err != nil {
		return f.err
	}
	if f.reply != nil {
		f.reply(in, out)
	}
	return nil
}

func testExpiry() time.Time { return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) }

// testCandidate is a candidate that the wire validates: its fence, grant and execution name the same attempt and scope.
func testCandidate(t *testing.T) discussionv1.Candidate {
	t.Helper()
	scope := orchv1.Scope{Surface: orchv1.DiscussionSurface, OwnerID: "owner-1", ContainerID: "container-1", AgentID: "agent-1"}
	body := json.RawMessage(`{"position":"ok"}`)
	canonical, err := discussionv1.Candidate{Body: body}.CanonicalBody()
	if err != nil {
		t.Fatal(err)
	}
	fence := orchv1.Fence{
		Binding: orchv1.LoopBinding{Scope: scope, BindingID: "binding-1", RouteKey: orchv1.SystemRoute, RouteEpoch: 1, BindingEpoch: 1, RuntimeGeneration: 1, ThreadIncarnation: "thread-1"},
		HostID:  "host-1", HostGeneration: 1, PrincipalID: "principal-1", CredentialVersion: "cred-1",
		DispatchFence: 1, PermitID: "permit-1", AttemptID: "attempt-1",
	}
	return discussionv1.Candidate{
		Execution: discussionv1.Execution{
			Route:  discussionv1.ParticipantRoute{Scope: scope, CycleID: "cycle-1", Profile: discussionv1.Profile, PinnedRef: "pin-1"},
			Origin: orchv1.OriginCoreTurn, RunID: "run-1", AttemptID: "attempt-1", Round: 0, ProductAttempt: 1,
			FrozenRevision: "rev-1", DeadlineAt: testExpiry(),
		},
		Grant: orchv1.OperationGrant{
			Header: wire.V1(), Issuer: wire.ServiceOrchestrator, Audience: wire.ServiceOrchestrator, GrantID: "grant-cand-1",
			Fence: fence, ActionKey: ports.CandidateAction, ArgsDigest: workleasev1.Digest(canonical), ExpiresAt: testExpiry(),
		},
		Body: body,
	}
}

func TestSubmitCandidateSendsTheExactCandidateAndChecksItsReceipt(t *testing.T) {
	cand := testCandidate(t)
	process := &fakeTransport{reply: func(in, out any) {
		sent, ok := in.(discussionv1.Candidate)
		if !ok {
			t.Fatalf("candidate body is %T", in)
		}
		*out.(*discussionv1.CandidateReceipt) = discussionv1.CandidateReceipt{
			Header: wire.V1(), Issuer: wire.ServiceOrchestrator, RunID: sent.Execution.RunID, AttemptID: sent.Execution.AttemptID,
			ActionKey: sent.Grant.ActionKey, BodyDigest: sent.Grant.ArgsDigest, ReceiptID: "receipt-1",
		}
	}}
	link := NewLink(process)
	receipt, err := link.SubmitCandidate(context.Background(), cand)
	if err != nil {
		t.Fatal(err)
	}
	if process.path != discussionv1.CandidatePath || process.route != hostv1.RouteClass || receipt.ReceiptID != "receipt-1" {
		t.Fatalf("candidate went to %q under %q, receipt %+v", process.path, process.route, receipt)
	}
}

func TestSubmitCandidateRefusesInvalidAndMismatchedCandidates(t *testing.T) {
	cand := testCandidate(t)
	cand.Grant.ArgsDigest = workleasev1.Digest([]byte("not the body"))
	process := &fakeTransport{}
	link := NewLink(process)
	if _, err := link.SubmitCandidate(context.Background(), cand); !errors.Is(err, workleasev1.ErrInvalid) || process.calls != 0 {
		t.Fatalf("digest of another body: err = %v, calls = %d", err, process.calls)
	}
	cand = testCandidate(t)
	process.reply = func(_, out any) {
		*out.(*discussionv1.CandidateReceipt) = discussionv1.CandidateReceipt{
			Header: wire.V1(), Issuer: wire.ServiceOrchestrator, RunID: "run-1", AttemptID: "attempt-1",
			ActionKey: ports.CandidateAction, BodyDigest: workleasev1.Digest([]byte("other")), ReceiptID: "receipt-1",
		}
	}
	if _, err := link.SubmitCandidate(context.Background(), cand); !errors.Is(err, errReceipt) {
		t.Fatalf("receipt of another body: err = %v", err)
	}
}

func TestSubmitCandidateMapsConflictAndClosedAttempt(t *testing.T) {
	conflict := NewLink(&fakeTransport{err: wire.NewError(wire.CodeIdempotencyConflict, "")})
	if _, err := conflict.SubmitCandidate(context.Background(), testCandidate(t)); !errors.Is(err, ports.ErrCandidateConflict) {
		t.Fatalf("conflict: err = %v", err)
	}
	closed := NewLink(&fakeTransport{err: wire.NewError(wire.CodeStaleFence, "")})
	if _, err := closed.SubmitCandidate(context.Background(), testCandidate(t)); !errors.Is(err, ports.ErrAttemptClosed) {
		t.Fatalf("closed attempt: err = %v", err)
	}
}

func TestEnvelopeCarriesTheDiscussionHandout(t *testing.T) {
	fence := testCandidate(t).Grant.Fence
	in := hostv1.DispatchEnvelope{AttemptID: "attempt-1", Discussion: &hostv1.DiscussionHandout{
		Fence: fence, Grant: hostv1.CandidateGrant{GrantID: "grant-cand-1", ActionKey: ports.CandidateAction, ExpiresAt: testExpiry()},
	}}
	h := Envelope(in).Discussion
	if h == nil || h.Fence != fence || h.GrantID != "grant-cand-1" || h.ActionKey != ports.CandidateAction || !h.ExpiresAt.Equal(testExpiry()) {
		t.Fatalf("handout = %+v", h)
	}
	if Envelope(hostv1.DispatchEnvelope{AttemptID: "attempt-1"}).Discussion != nil {
		t.Fatal("a dispatch without a handout carries one")
	}
}
