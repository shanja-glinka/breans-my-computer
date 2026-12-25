package hostworker

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/discussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// Receipt codes of a shared-loop Discussion attempt. The first group refuses an attempt before any turn starts (no_send); the second
// fails an attempt that already ran, with the reason of the candidate.
const (
	linkUnconfigured     = "discussion_link_unconfigured"
	freshThreadRequired  = "discussion_fresh_thread_required"
	loopHandoutInvalid   = "discussion_handout_invalid"
	grantExpired         = "discussion_grant_expired"
	candidateInvalid     = "discussion_candidate_invalid"
	candidateConflict    = "discussion_candidate_conflict"
	attemptClosed        = "discussion_attempt_closed"
	candidateUnavailable = "discussion_candidate_unavailable"
	candidateRefused     = "discussion_candidate_refused"
	// candidateAttempts bounds the sends of one candidate; a repeat of the same candidate is answered with the same receipt.
	candidateAttempts = 3
)

// refusal returns the code that refuses a shared-loop Discussion envelope before any work starts, or "" when it may run. The attempt
// runs fresh: it never continues a native session, and its handout must be complete and unexpired on the port clock.
func (w *Worker) refusal(env ports.Envelope) string {
	h := env.Discussion
	switch {
	case w.cfg.DiscussionLink == nil:
		return linkUnconfigured
	case !linkReady(w.cfg.DiscussionLink):
		return linkUnconfigured
	case h == nil:
		return loopHandoutInvalid
	case env.Mode != ports.ModeStart || env.Payload.ContextMode != "reconstruct" || env.Payload.WantResume ||
		(env.Session != nil && env.Session.NativeHandle != ""):
		return freshThreadRequired
	case !h.Fence.Valid() || !h.Execution.Valid() || h.GrantID == "" || h.ActionKey != ports.CandidateAction || !w.loopHandoutOfEnvelope(env):
		return loopHandoutInvalid
	case !w.cfg.Now().Before(h.ExpiresAt):
		return grantExpired
	}
	return ""
}

// loopHandoutOfEnvelope reports whether the handout belongs to the envelope that carries it (IMPL-083 phase 5 F19): its fence names this host,
// the attempt, dispatch fence, host registration generation, principal and credential version of the envelope (IMPL-083 phase 5 FIN-ORCH-04: a
// nested fence of another generation than the envelope is refused before the CLI starts), its execution is the attempt of that fence, and the
// scope of its binding is the scope of the route it executes. A handout of another attempt or scope is refused before the CLI starts.
func (w *Worker) loopHandoutOfEnvelope(env ports.Envelope) bool {
	h := env.Discussion
	f := h.Fence
	return f.HostID == w.cfg.HostID && f.AttemptID == env.AttemptID && f.DispatchFence == env.Fence &&
		f.HostGeneration == env.HostGeneration &&
		f.PrincipalID == env.PrincipalID && f.CredentialVersion == env.CredentialVersion &&
		h.Execution.AttemptID == f.AttemptID && f.Binding.Scope == h.Execution.Route.Scope
}

// finishDiscussion ends a successful shared-loop Discussion attempt. Its usage is recorded first; then the candidate is built from the
// handout and the body the CLI wrote, and accepted by the Orchestrator; only then the result goes out. A refused candidate fails the attempt.
func (w *Worker) finishDiscussion(ctx context.Context, a *attempt, result ports.TurnResult, continuation contextstate.Continuation) {
	if result.Usage != nil {
		if err := a.send(ctx, orch.ReceiptUsage, result.Usage); err != nil {
			return
		}
	}
	h := a.pub
	if !w.cfg.Now().Before(h.ExpiresAt) {
		_ = a.send(ctx, orch.ReceiptError, failure{Code: grantExpired})
		return
	}
	// The run itself succeeded; what it produced decides the result of the attempt (IMPL-083 phase 5 D05/F07). A body that cannot be a
	// candidate (empty or not an object) and a candidate that conflicts with the one already held both end the run with a present
	// result, so the Orchestrator seals a present empty or conflicting Result and Core takes its correction branch; only a refusal of
	// the attempt itself fails it.
	cand, err := candidateOf(*h, result.Output)
	switch {
	case err != nil:
		result.Output = presentOutput(result.Output)
	default:
		code := w.submitCandidate(ctx, cand)
		switch code {
		case "":
		case candidateConflict:
			result.Output = presentOutput(result.Output)
		default:
			_ = a.send(ctx, orch.ReceiptError, failure{Code: code})
			return
		}
	}
	result.NativeHandle = ""
	result.Continuation = string(continuation.Outcome)
	_ = a.send(ctx, orch.ReceiptResult, resultReceipt{TurnResult: result, ContinuationReason: continuation.Reason})
}

// candidateOf builds the candidate of the attempt: the execution, fence, grant and expiry are the ones the handout issued, and the argument
// digest is taken over the canonical body. Nothing of them is computed from the host's own data.
func candidateOf(h ports.DiscussionHandout, body json.RawMessage) (discussionv1.Candidate, error) {
	cand := discussionv1.Candidate{
		Header:    wire.V1(),
		Execution: h.Execution,
		Grant: orchv1.OperationGrant{
			Header: wire.V1(), Issuer: wire.ServiceOrchestrator, Audience: wire.ServiceOrchestrator,
			GrantID: h.GrantID, Fence: h.Fence, ActionKey: h.ActionKey, ExpiresAt: h.ExpiresAt,
		},
		Body: body,
	}
	canonical, err := cand.CanonicalBody()
	if err != nil {
		return discussionv1.Candidate{}, err
	}
	cand.Grant.ArgsDigest = workleasev1.Digest(canonical)
	return cand, nil
}

// submitCandidate sends the candidate, retrying only a send whose outcome is unknown, and returns the refusal code or "".
func (w *Worker) submitCandidate(ctx context.Context, cand discussionv1.Candidate) string {
	for try := 1; ; try++ {
		_, err := w.cfg.DiscussionLink.SubmitCandidate(ctx, cand)
		if err == nil {
			return ""
		}
		if wire.CodeOf(err) == wire.CodeUnavailable && try < candidateAttempts && sleep(ctx, w.cfg.Backoff) {
			continue
		}
		return candidateRefusal(err)
	}
}

// candidateRefusal names the reason of a candidate that was not accepted.
func candidateRefusal(err error) string {
	switch {
	case errors.Is(err, ports.ErrCandidateConflict):
		return candidateConflict
	case errors.Is(err, ports.ErrAttemptClosed):
		return attemptClosed
	case wire.CodeOf(err) == wire.CodeUnavailable:
		return candidateUnavailable
	case errors.Is(err, workleasev1.ErrInvalid):
		return candidateInvalid
	}
	return candidateRefused
}

// linkReady reports whether link may carry a shared-loop attempt now: the candidate link of the host is ready once it is configured.
func linkReady(link ports.LoopHostLink) bool {
	if link == nil {
		return false
	}
	if r, ok := link.(interface{ Ready() bool }); ok {
		return r.Ready()
	}
	return true
}

// presentOutput keeps a run's output present in its result receipt: an absent or null output becomes the empty JSON string, so the seal
// tells a run that produced no candidate (a present empty Result, which Core corrects) from a run whose transport lost the result.
func presentOutput(output json.RawMessage) json.RawMessage {
	if len(output) == 0 || string(output) == "null" {
		return json.RawMessage(`""`)
	}
	return output
}
