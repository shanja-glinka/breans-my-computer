package wire

import (
	"errors"
	"fmt"
)

// Version is the only contract version understood by this build. Every DTO
// carries it as "v"; a body with another value is refused with
// [CodeUnsupportedContract].
const Version = 1

// MachinePathPrefix is the common prefix of machine routes:
// POST /internal/v1/<resource>:<verb>.
const MachinePathPrefix = "/internal/v1/"

// Code is a stable, machine-readable error code of a private contract.
type Code string

// Error codes shared by all private contracts. Codes are part of the wire
// contract: a new meaning needs a new code, never a reused one.
const (
	CodeUnsupportedContract      Code = "unsupported_contract"
	CodeInvalidRequest           Code = "invalid_request"
	CodeUnauthenticated          Code = "unauthenticated"
	CodeForbidden                Code = "forbidden"
	CodeNotFound                 Code = "not_found"
	CodeIdempotencyConflict      Code = "idempotency_conflict"
	CodeNotApproved              Code = "not_approved"
	CodeMessageRateLimited       Code = "message_rate_limited"
	CodeAdmissionUnavailable     Code = "admission_unavailable"
	CodeInvalidState             Code = "invalid_state"
	CodePermitHeld               Code = "permit_held"
	CodePermitDenied             Code = "permit_denied"
	CodeProviderAuthorityChanged Code = "provider_authority_changed"
	CodeQuotaUnavailable         Code = "quota_unavailable"
	CodeAgentDisabled            Code = "agent_disabled"
	// CodeAgentSessionUnknown refuses a permit for a turn whose logical
	// agent session does not exist (AP-I12 of IMPL-040).
	CodeAgentSessionUnknown Code = "agent_session_unknown"
	CodeAgentUnavailable    Code = "agent_unavailable"
	// CodeResourceUnavailable refuses a platform run when no registered worker
	// subscription is available to users (IMPL-050 D-A); not a quota refusal.
	CodeResourceUnavailable Code = "resource_unavailable"
	// Own-resource refusals (IMPL-050): the requester's chosen own key is
	// missing or over its limit, or their chosen own computer is offline.
	CodeOwnKeyMissing Code = "own_key_missing"
	CodeOwnKeyLimit   Code = "own_key_limit"
	// CodeOwnComputerOffline identifies an eligible Messenger computer that is offline.
	CodeOwnComputerOffline     Code = "own_computer_offline"
	CodeOwnComputerUnavailable Code = "own_computer_unavailable"
	CodeOwnComputerRejected    Code = "own_computer_rejected"
	// CodeOwnComputerConsent is a run refused because the owner has not confirmed «use my sign-in» (D-165).
	CodeOwnComputerConsent Code = "own_computer_consent"
	// CodeGroupOwnerOnly refuses a group member's turn on the owner's computer.
	CodeGroupOwnerOnly      Code = "group_owner_only"
	CodeMediaAttached       Code = "media_attached"
	CodeBindingConflict     Code = "binding_conflict"
	CodeStaleFence          Code = "stale_fence"
	CodeStaleAuthorityEpoch Code = "stale_authority_epoch"
	CodeTaskNotCancellable  Code = "task_not_cancellable"
	CodeUnavailable         Code = "unavailable"
	CodeInternal            Code = "internal"
	// CodeInputTooLarge refuses a run whose frozen input is larger than the
	// plan's technical input bound (D-66, clarified 26 October 2026); not a
	// quota refusal.
	CodeInputTooLarge Code = "input_too_large"
	// Refusals of the worker administration routes (IMPL-059 B9a): each names its
	// own cause so the panel can say what to do instead of a generic state error.
	CodeWorkerNotDisabled  Code = "worker_not_disabled"
	CodeWorkerInUse        Code = "worker_in_use"
	CodeWorkerNotDeletable Code = "worker_not_deletable"
	CodeWorkerNotEnrolled  Code = "worker_not_enrolled"
	// CodeNoOtherWorker refuses to unload the only worker that serves a provider (D-226 item 8).
	CodeNoOtherWorker Code = "no_other_worker"
	// Refusals of the SSH access routes (IMPL-059 B6c-1): a step on the machine failed (the
	// message is one fixed safe word), the worker is being deleted, or a plain delete was asked
	// for a worker whose machine the Orchestrator prepared.
	CodeSSHFailure      Code = "ssh_failure"
	CodeWorkerDeleting  Code = "worker_deleting"
	CodeWorkerHasAccess Code = "worker_has_ssh_access"
	// Refusals of the worker profile routes (IMPL-059 B8a3). CodeSecretsUnavailable answers every profile
	// route when the Orchestrator has no ORCH_SECRETS_KEY; the other codes name the cause of a refused save.
	// The validation refusals of a profile answer CodeInvalidRequest with the domain reason as the message.
	CodeSecretsUnavailable           Code = "secrets_unavailable"
	CodeWorkerProfileVersionConflict Code = "worker_profile_version_conflict"
	CodeWorkerProfileCycle           Code = "worker_profile_cycle"
	CodeWorkerProfileDepth           Code = "worker_profile_depth"
	CodeWorkerProfileInUse           Code = "worker_profile_in_use"
	CodeWorkerProfileUnavailable     Code = "worker_profile_unavailable"
	CodeWorkerProfileSecretMissing   Code = "worker_profile_secret_missing"
	CodeWorkerProfileSecretConflict  Code = "worker_profile_secret_conflict"
	// CodeWorkerProfileDigestMismatch answers a host that asks for a snapshot under a digest its session does not record (IMPL-059 B8c).
	CodeWorkerProfileDigestMismatch Code = "worker_profile_digest_mismatch"
)

// Error is the JSON body of every non-2xx machine response and the Go error
// returned by clients. RetryAfterMs is set only for
// [CodeMessageRateLimited] and other retryable refusals.
type Error struct {
	V            int    `json:"v"`
	Code         Code   `json:"code"`
	Message      string `json:"message,omitempty"`
	RetryAfterMs int64  `json:"retryAfterMs,omitempty"`
}

// Error implements error with the code and optional message.
func (e *Error) Error() string {
	if e.Message == "" {
		return string(e.Code)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// NewError builds a versioned error body.
func NewError(code Code, message string) *Error {
	return &Error{V: Version, Code: code, Message: message}
}

// CodeOf returns the wire code carried by err, or "" when err is not a
// wire error. It unwraps.
func CodeOf(err error) Code {
	if we, ok := errors.AsType[*Error](err); ok {
		return we.Code
	}
	return ""
}

// CheckVersion refuses any contract version other than [Version].
func CheckVersion(v int) error {
	if v != Version {
		return NewError(CodeUnsupportedContract, fmt.Sprintf("contract version %d", v))
	}
	return nil
}

// Versioned is implemented by every request and response DTO so that one
// transport helper can check versions without knowing the type.
type Versioned interface {
	ContractVersion() int
}

// Header is embedded by DTOs to carry "v" and satisfy [Versioned].
type Header struct {
	V int `json:"v"`
}

// ContractVersion returns the carried version.
func (h Header) ContractVersion() int { return h.V }

// V1 returns a header for the current version.
func V1() Header { return Header{V: Version} }
