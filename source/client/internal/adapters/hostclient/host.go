package hostclient

import (
	"context"
	"errors"
	"fmt"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/discussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// errReceipt reports an F5 receipt that does not match the request it answers; the call fails and never succeeds.
var errReceipt = errors.New("receipt does not match its request")

// errLinkUnconfigured reports a candidate link built without a transport. It carries no candidate and never answers as if it did.
var errLinkUnconfigured = errors.New("candidate link has no transport")

var _ ports.LoopHostLink = (*Link)(nil)

// Link is the candidate side of the host link of a Discussion attempt. The candidate goes out on the machine transport of the host, the
// same signed route as its other calls; the Orchestrator fences it by the host registration generation of the attempt.
type Link struct {
	transport Transport
}

// NewLink returns the candidate link over transport, the machine transport of the host. A link built without a transport is not ready
// ([Link.Ready]) and refuses every candidate with an error.
func NewLink(transport Transport) *Link {
	return &Link{transport: transport}
}

// Ready reports whether the link has a transport to send a candidate on. The host announces the Discussion capability, and takes a
// Discussion turn, only with a ready link.
func (l *Link) Ready() bool {
	return l != nil && l.transport != nil
}

// SubmitCandidate implements [ports.LoopHostLink]. The candidate is validated before it is sent, and its receipt must name exactly this
// candidate.
func (l *Link) SubmitCandidate(ctx context.Context, cand discussionv1.Candidate) (discussionv1.CandidateReceipt, error) {
	if !l.Ready() {
		return discussionv1.CandidateReceipt{}, errLinkUnconfigured
	}
	cand.Header = wire.V1()
	if err := cand.Validate(); err != nil {
		return discussionv1.CandidateReceipt{}, err
	}
	var out discussionv1.CandidateReceipt
	if err := l.transport.Post(ctx, discussionv1.CandidatePath, hostv1.RouteClass, cand, &out); err != nil {
		return discussionv1.CandidateReceipt{}, candidateRefusal(err)
	}
	if !out.Matches(cand) {
		return discussionv1.CandidateReceipt{}, fmt.Errorf("%w: %w", errReceipt, workleasev1.ErrInvalid)
	}
	return out, nil
}

// candidateRefusal names the refusals of a candidate: a candidate that conflicts with the buffered one, and an attempt that is closed.
func candidateRefusal(err error) error {
	switch wire.CodeOf(err) {
	case wire.CodeIdempotencyConflict:
		return errors.Join(ports.ErrCandidateConflict, err)
	case wire.CodeStaleFence:
		return errors.Join(ports.ErrAttemptClosed, err)
	}
	return err
}
