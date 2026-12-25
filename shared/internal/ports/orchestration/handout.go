package orchestration

import (
	"errors"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/discussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// CandidateAction is the action key of the one candidate a live Discussion attempt submits; the grant of the candidate names it.
const CandidateAction = "submit_discussion_result"

// ErrHandoutStale reports a Discussion attempt that cannot be handed out now: the handout stored for the attempt belongs to another
// host, host registration generation, principal, credential version or dispatch fence, or the fence of the attempt cannot be issued from
// its parts. The poll closes such an attempt unsent.
var ErrHandoutStale = errors.New("discussion attempt cannot be handed out under the current host registration")

// DiscussionHandout is the fenced authority of one Discussion attempt handed to its host: the fence the attempt runs under and the
// one-use grant template of its candidate. The host completes the grant with the Orchestrator as issuer and audience and with the argument
// digest of the candidate body.
type DiscussionHandout struct {
	// Fence is the authority the attempt runs under; later inventory refreshes do not change it.
	Fence orchv1.Fence
	// GrantID identifies the one-use grant of the candidate of the attempt.
	GrantID string
	// ActionKey is the action the candidate grant names; it is CandidateAction.
	ActionKey string
	// ExpiresAt is the expiry of the candidate grant, the deadline of the job, in UTC.
	ExpiresAt time.Time
	// Execution is the execution identity of the attempt, derived from the frozen basis of its job; the candidate echoes it exactly.
	Execution discussionv1.Execution
}
