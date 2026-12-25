package orchestration

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Host kinds stored in orchestrator.hosts.kind. main is the static HMAC
// worker of the platform, personal an owner machine, shared a worker that the
// administrator connects from the panel (D-92).
const (
	HostKindMain     = "main"
	HostKindShared   = "shared"
	HostKindPersonal = "personal"
)

// ReasonWorkerDisabled is the failure code of a job cancelled because its
// worker was disabled, and the reason of a work session stopped the same way.
const ReasonWorkerDisabled = "worker_disabled"

// ErrSharedWorkerDenied refuses shared worker creation, enrollment proof, or a
// lifecycle change that the current enrollment state does not allow.
var ErrSharedWorkerDenied = errors.New("shared worker authority denied")

// ErrWorkerNotDeletable refuses deletion of a worker that is not a shared worker; the main worker is never deleted.
var ErrWorkerNotDeletable = errors.New("worker cannot be deleted")

// ErrWorkerNotDisabled refuses deletion of an enabled worker; it must be disabled first.
var ErrWorkerNotDisabled = errors.New("worker must be disabled before deletion")

// ErrWorkerInUse refuses deletion while the worker still holds session bindings,
// work sessions, or attempts that may still report to it.
var ErrWorkerInUse = errors.New("worker still holds sessions or attempts")

// ErrWorkerNotEnrolled refuses to enable a shared worker that has no active
// enrolled credential: its machine has not connected yet.
var ErrWorkerNotEnrolled = errors.New("worker is not enrolled")

// ErrWorkerDisabled refuses to resume a principal of a disabled worker: the
// worker is enabled first, and its enable resumes the principals it paused.
var ErrWorkerDisabled = errors.New("worker is disabled")

// PauseReasonManual is the pause reason (orchestrator.principals.pause_reason) of
// an administrator's stop. A worker disable that paused an active principal records
// [ReasonWorkerDisabled] instead; the empty reason is neither. A first login on
// the binding does not clear a manual reason.
const PauseReasonManual = "manual"

// ValidWorkerProvider reports whether provider is a provider a worker may be
// allowed to run: the configured runtimes of the platform.
func ValidWorkerProvider(provider string) bool {
	return slices.Contains(wire.RuntimeExecutors(), provider)
}

// ValidWorkerProviders checks an allowed-provider list: at most the known
// providers, each once. An empty list means every provider is allowed.
func ValidWorkerProviders(providers []string) error {
	if len(providers) > len(wire.RuntimeExecutors()) {
		return ErrInvalid
	}
	for i, p := range providers {
		if !ValidWorkerProvider(p) || slices.Contains(providers[:i], p) {
			return ErrInvalid
		}
	}
	return nil
}

// SharedPrincipalID builds the only principal identifier a shared worker may
// register for provider: the host id and the provider joined by "-". Because
// host ids are unique, no other host can register the same identifier.
func SharedPrincipalID(hostID, provider string) string { return hostID + "-" + provider }

// SharedWorkerDraft is a shared worker awaiting enrollment: its host row and
// the one-time challenge, holding only the SHA-256 digest of the token.
type SharedWorkerDraft struct {
	HostID           string
	DisplayName      string
	AllowedProviders []string
	ChallengeID      string
	TokenDigest      []byte
	ExpiresAt        time.Time
	CreatedBy        string
}

// SharedEnrollment is the machine's signed response to one enrollment challenge.
type SharedEnrollment struct {
	ChallengeID string `json:"challengeId"`
	Token       string `json:"token"`
	HostID      string `json:"hostId"`
	PublicKey   []byte `json:"publicKey"`
	Signature   []byte `json:"signature"`
}

// SigningBytes binds the proof to the exact challenge, host and new key.
func (e SharedEnrollment) SigningBytes() []byte {
	e.Signature = nil
	raw, _ := json.Marshal(e) // only JSON-safe values
	return append([]byte("breans-shared-enrollment-v1:"), raw...)
}

// Proves checks key possession and the host identifier; a claimed label is not enough.
func (e SharedEnrollment) Proves() bool {
	return e.ChallengeID != "" && e.Token != "" && ValidHostID(e.HostID) && len(e.PublicKey) == ed25519.PublicKeySize && ed25519.Verify(e.PublicKey, e.SigningBytes(), e.Signature)
}

// SharedPeer is the current public machine credential of a shared host.
// State is "pending" when no credential is enrolled yet, otherwise the
// shared_workers state. Generation fences the credential.
type SharedPeer struct {
	PublicKey  []byte
	Generation int64
	State      string
}

// WorkerPrincipal is one principal of a worker, without credentials. AuthMode
// lets the administrative layer tell a subscription that waits for its first
// login (cli_login without a credential version) from one that needs none.
type WorkerPrincipal struct {
	ID, Provider, State, AuthMode, CredentialVersion string
	// Check is the latest check of the principal's current login (IMPL-059 B12), nil when there
	// is none: no check yet, or only one of an earlier login version (H1).
	Check *StoredCheck
}

// Worker is the administrative projection of a main or shared host. State is
// the host admission state; EnrollmentState is the shared credential state and
// is empty for the main worker.
type Worker struct {
	HostID           string
	Kind             string
	DisplayName      string
	Enabled          bool
	AllowedProviders []string
	State            string
	EnrollmentState  string
	LastSeenAt       time.Time
	// Version is the version the worker announced when it registered last (hosts.version).
	Version    string
	Principals []WorkerPrincipal
	// Lifecycle is [LifecycleActive] or [LifecycleDeleting]. AccessState is the state of
	// the worker's SSH access ([AccessState]), empty for a worker without one.
	Lifecycle   string
	AccessState string
	// Counters shown before a disable (IMPL-059 B9a): attempts not yet settled
	// (outcome-unknown included), live work sessions and agent sessions pinned
	// to the worker.
	ActiveAttempts   int
	LiveWorkSessions int
	PinnedSessions   int
	// Unloading: new work goes to other workers, the sessions tied to this one stay with it (D-226 item 8).
	Unloading bool
	// Load is the last report of the machine; nil when it never sent one.
	Load *WorkerLoad
	// PeopleDay and TurnsDay are how many people the worker answered in the last 24 hours and how many turns it took.
	PeopleDay, TurnsDay int
}

// WorkerLoad is what the machine of a worker measured; nil means that it cannot measure the value. The disk is the one that holds the sessions.
type WorkerLoad struct {
	CPUPercent      *float64  `json:"cpuPercent,omitempty"`
	MemoryTotal     *float64  `json:"memoryTotal,omitempty"`
	MemoryAvailable *float64  `json:"memoryAvailable,omitempty"`
	DiskTotal       *float64  `json:"diskTotal,omitempty"`
	DiskAvailable   *float64  `json:"diskAvailable,omitempty"`
	At              time.Time `json:"-"`
}

// Valid reports whether every measured value is one a machine can have.
func (l WorkerLoad) Valid() bool {
	for _, v := range []*float64{l.CPUPercent, l.MemoryTotal, l.MemoryAvailable, l.DiskTotal, l.DiskAvailable} {
		if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0) {
			return false
		}
	}
	return true
}

// ErrNoOtherWorker refuses to unload a worker that alone serves a provider: its new work would have nowhere to go.
var ErrNoOtherWorker = errors.New("no other worker can take the work")

// ValidHostID admits the lower-case host identifier alphabet of machine labels.
func ValidHostID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}
