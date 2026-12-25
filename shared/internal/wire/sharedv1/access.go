package sharedv1

import (
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// AccessBudget is the time one SSH access call may take end to end: the Orchestrator allows its
// handlers this long to answer (the write deadline) and the Core client waits this long. It
// covers the connect, the handshake, the wait for the machine lock, the command and a cleanup after
// a failure, which the 5 s of a plain machine call and the poll-sized write timeout do not.
const AccessBudget = 240 * time.Second

// Administrative routes of the SSH access to a shared worker (IMPL-059 B6c-1); Core issuer only.
// A refusal of a step is a wire error with code [wire.CodeSSHFailure] whose message is one fixed
// safe word of the SSH codes of the orchestration domain (orchestration.SSHCode): unreachable, timeout,
// auth_failed, host_key_changed, address_refused, target_refused, busy, failed, bad_args, needs_password,
// key_rejected, fingerprint_mismatch, secrets_unavailable, bad_state, replace_pending, bundle_unavailable,
// public_url_missing, not_drained, enrolled_other_key or unit_not_stopped. The job routes below use the same
// words: a refused start is such a wire error, and a failed job carries its word in JobResponse.ErrorCode.
// A worker being deleted is refused with [wire.CodeWorkerDeleting] and a plain delete
// of a worker with access with [wire.CodeWorkerHasAccess].
const (
	AccessCreatePath  = wire.MachinePathPrefix + "shared-workers:access-create"
	AccessReadPath    = wire.MachinePathPrefix + "shared-workers:access-read"
	AccessConfirmPath = wire.MachinePathPrefix + "shared-workers:access-confirm"
	AccessKeyPath     = wire.MachinePathPrefix + "shared-workers:access-install-key"
	AccessVerifyPath  = wire.MachinePathPrefix + "shared-workers:access-verify-key"
	AccessReplacePath = wire.MachinePathPrefix + "shared-workers:access-replace"
	// AccessCancelPath takes a pending replacement key (or the first, unproved line) off the machine
	// through the key that works and drops it; it takes an [AccessRequest].
	AccessCancelPath = wire.MachinePathPrefix + "shared-workers:access-cancel-replace"
)

// Routes of the preparation jobs of a shared worker's machine (IMPL-059 B6c-2a); Core issuer only.
// Starting a job answers at once with the queued job; the Orchestrator runs it in the background and
// the panel reads its state. A refusal is a wire error with code [wire.CodeSSHFailure] and one safe
// word (see the list above), or [wire.CodeInvalidState] when the worker already has an active job
// and [wire.CodeWorkerDeleting] for a worker being deleted.
const (
	JobInstallPath = wire.MachinePathPrefix + "shared-workers:job-install"
	JobUpdatePath  = wire.MachinePathPrefix + "shared-workers:job-update"
	JobReadPath    = wire.MachinePathPrefix + "shared-workers:job-read"
	JobCancelPath  = wire.MachinePathPrefix + "shared-workers:job-cancel"
)

// JobRequest names a worker and the administrator who acts (a read ignores the actor): it starts the
// install or the update of the program on the worker's machine, or reads its newest job.
type JobRequest struct {
	wire.Header
	HostID string `json:"hostId"`
	Actor  string `json:"actor"`
}

// JobCancelRequest asks one job to stop. A queued job ends at once; a running one stops between its
// steps, after the unit it started on the machine has finished.
type JobCancelRequest struct {
	wire.Header
	JobID string `json:"jobId"`
	Actor string `json:"actor"`
}

// JobResponse is a preparation job without any secret. Kind is install, update or uninstall; State is queued,
// running, cancel_requested, succeeded, failed or cancelled; Step is the step the runner is on or stopped at
// (check, stop, bundle, apt, unit, pair, start, keyline, finish); ErrorCode is the safe word of a failed job
// and empty otherwise. ReleaseSHA and BundleSumsHash name what was sent to the machine.
type JobResponse struct {
	wire.Header
	JobID          string    `json:"jobId"`
	HostID         string    `json:"hostId"`
	Kind           string    `json:"kind"`
	State          string    `json:"state"`
	Step           string    `json:"step,omitempty"`
	ErrorCode      string    `json:"errorCode,omitempty"`
	ReleaseSHA     string    `json:"releaseSha,omitempty"`
	BundleSumsHash string    `json:"bundleSumsHash,omitempty"`
	CreatedBy      string    `json:"createdBy"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
	FinishedAt     time.Time `json:"finishedAt,omitzero"`
}

// AccessCreateRequest creates a disabled shared worker with SSH access to Address:Port (port 0 means
// 22). ExpectedFingerprint is optional; a handshake that shows another key is refused. No
// enrolment token is returned.
type AccessCreateRequest struct {
	wire.Header
	DisplayName         string   `json:"displayName"`
	Address             string   `json:"address"`
	Port                int      `json:"port"`
	AllowedProviders    []string `json:"allowedProviders"`
	ExpectedFingerprint string   `json:"expectedFingerprint,omitempty"`
	CreatedBy           string   `json:"createdBy"`
}

// AccessRequest names one worker and the administrator who acts (read ignores the actor).
type AccessRequest struct {
	wire.Header
	HostID string `json:"hostId"`
	Actor  string `json:"actor"`
}

// AccessConfirmRequest confirms the fingerprint as ssh-keygen -lf shows it.
type AccessConfirmRequest struct {
	wire.Header
	HostID      string `json:"hostId"`
	Fingerprint string `json:"fingerprint"`
	Actor       string `json:"actor"`
}

// AccessKeyRequest carries the root password of the machine for one install of the
// Orchestrator's key. The password is used once and is never stored, logged or returned.
type AccessKeyRequest struct {
	wire.Header
	HostID   string `json:"hostId"`
	Password string `json:"password"`
	Actor    string `json:"actor"`
}

// AccessReplaceRequest starts the trust steps again; an empty address or zero port keeps the stored one.
type AccessReplaceRequest struct {
	wire.Header
	HostID              string `json:"hostId"`
	Address             string `json:"address,omitempty"`
	Port                int    `json:"port,omitempty"`
	ExpectedFingerprint string `json:"expectedFingerprint,omitempty"`
	Actor               string `json:"actor"`
}

// AccessResponse is the access without any secret. AuthorizedLine is the line to paste into
// /root/.ssh/authorized_keys on the fallback path; while ReplacePending is set it is the line of the
// replacement key, and the current access keeps working until that key is installed. It is absent
// (and so is every public key of the access) while State is fingerprint_pending or revoked: the line
// appears only after the host key fingerprint is confirmed. State is
// fingerprint_pending, fingerprint_confirmed, key_installing (the first line may stand on the
// machine, so it cannot change), key_installed or revoked.
type AccessResponse struct {
	wire.Header
	HostID         string    `json:"hostId"`
	Address        string    `json:"address"`
	Port           int       `json:"port"`
	HostKeyType    string    `json:"hostKeyType"`
	Fingerprint    string    `json:"fingerprint"`
	ConfirmedBy    string    `json:"confirmedBy,omitempty"`
	ConfirmedAt    time.Time `json:"confirmedAt,omitzero"`
	State          string    `json:"state"`
	ReplacePending bool      `json:"replacePending,omitempty"`
	AuthorizedLine string    `json:"authorizedLine,omitempty"`
}
