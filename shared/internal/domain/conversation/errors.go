package conversation

import (
	"errors"
	"time"
)

// Domain errors. Adapters translate them into transport codes in exactly
// one presenter per transport.
var (
	ErrUnauthenticated             = errors.New("sign-in required")
	ErrNotApproved                 = errors.New("account is not approved")
	ErrNotFound                    = errors.New("not found")
	ErrForbidden                   = errors.New("forbidden")
	ErrNotOwner                    = errors.New("only the conversation owner may do this")
	ErrBanned                      = errors.New("banned from this conversation")
	ErrPersonBlocked               = errors.New("person blocked")
	ErrIdempotencyConflict         = errors.New("client request id already names different input")
	ErrVersionConflict             = errors.New("conversation changed; refresh and retry")
	ErrRevisionConflict            = errors.New("message changed; refresh and retry")
	ErrAdmissionUnavailable        = errors.New("message admission is unavailable")
	ErrExternalInboxWaitLimit      = errors.New("no external inbox wait slot is available")
	ErrInvitationUnavailable       = errors.New("invitation is unavailable")
	ErrInvitationRate              = errors.New("too many invitations")
	ErrAgentNotFound               = errors.New("agent not found")
	ErrAgentDisabled               = errors.New("agent is disabled")
	ErrAgentArchived               = errors.New("agent is archived; it takes no new conversations (D-149)")
	ErrAgentUnavailable            = errors.New("agent is unavailable")
	ErrPersonalRoleNotFound        = errors.New("personal role revision not found")
	ErrInvalidPersonalRoleSnapshot = errors.New("invalid personal role snapshot")
	ErrAttachmentUnavailable       = errors.New("attachment is unavailable")
	ErrTaskNotCancellable          = errors.New("task is not cancellable")
	ErrTaskNotRetryable            = errors.New("task is not retryable")
	ErrQuotaUnavailable            = errors.New("owner agent budget is unavailable")
	ErrResyncRequired              = errors.New("resync required")
	ErrStaleCursor                 = errors.New("stale cursor")
	// ErrLoopUnavailable reports that a loop_required_v1 conversation has no assistant loop to run the turn on.
	ErrLoopUnavailable = errors.New("the assistant loop is unavailable for this conversation")
	// ErrDuplicate is returned by stores for a unique key that already
	// exists; use cases turn it into a replay or a conflict.
	ErrDuplicate = errors.New("duplicate")
	// ErrRecipientRestricted reports an action Core's blacklist forbids
	// (D-108 item 6): a message or a new personal conversation to a person who
	// blocked the sender, an invitation to such a person, an agent its group
	// owner blocked. The text names no blocker.
	ErrRecipientRestricted = errors.New("the recipient restricted this action")
)

// ValidationError reports invalid input with a safe message.
type ValidationError struct{ Reason string }

// Error returns the safe reason.
func (e *ValidationError) Error() string { return e.Reason }

// Invalid builds a [ValidationError].
func Invalid(reason string) error { return &ValidationError{Reason: reason} }

// RateLimitedError is the shared 2 messages/second refusal (D-66, UA-06);
// RetryAfter comes from Core, the single owner of the window.
type RateLimitedError struct{ RetryAfter time.Duration }

// Error describes the refusal.
func (e *RateLimitedError) Error() string { return "send at most two messages per second" }
