package sharedv1

import (
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Private contract routes. Administrative routes accept only the Core issuer;
// the enrollment route accepts only a proof of the enrolling machine's key and
// the one-time token of its challenge.
const (
	RouteClass    = "shared_worker_control"
	CreatePath    = wire.MachinePathPrefix + "shared-workers:create"
	EnrollPath    = wire.MachinePathPrefix + "shared-workers:enroll"
	ReissuePath   = wire.MachinePathPrefix + "shared-workers:reissue"
	ListPath      = wire.MachinePathPrefix + "shared-workers:list"
	ReadPath      = wire.MachinePathPrefix + "shared-workers:read"
	EnabledPath   = wire.MachinePathPrefix + "shared-workers:enabled"
	ProvidersPath = wire.MachinePathPrefix + "shared-workers:providers"
	DeletePath    = wire.MachinePathPrefix + "shared-workers:delete"
	UnloadPath    = wire.MachinePathPrefix + "shared-workers:unload"
)

// CreateRequest asks for a new disabled shared worker with its one-time enrollment.
type CreateRequest struct {
	wire.Header
	DisplayName      string   `json:"displayName"`
	AllowedProviders []string `json:"allowedProviders"`
	CreatedBy        string   `json:"createdBy"`
}

// ReissueRequest asks for a new one-time enrollment token for a shared worker that has not
// connected yet; the old token stops working. CreatedBy is the administrator who asks.
type ReissueRequest struct {
	wire.Header
	HostID    string `json:"hostId"`
	CreatedBy string `json:"createdBy"`
}

// CreateResponse carries the host identifier and the one-time token, which is never shown again.
// OrchURL is the public base address (ORCH_PUBLIC_URL) the new machine connects to, empty when
// the Orchestrator has none configured; the token is also the answer of a reissue.
type CreateResponse struct {
	wire.Header
	ID        string    `json:"id"`
	HostID    string    `json:"hostId"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
	OrchURL   string    `json:"orchUrl,omitempty"`
}

// EnrollRequest proves possession of the new machine's key for one challenge.
type EnrollRequest struct {
	wire.Header
	ChallengeID string `json:"challengeId"`
	Token       string `json:"token"`
	HostID      string `json:"hostId"`
	PublicKey   []byte `json:"publicKey"`
	Signature   []byte `json:"signature"`
}

// Principal is one registered principal of a worker, without credentials. Check is the latest
// login and limit check of its present login (IMPL-059 B12), absent when there is none.
type Principal struct {
	ID                string          `json:"id"`
	Provider          string          `json:"provider"`
	State             string          `json:"state"`
	AuthMode          string          `json:"authMode"`
	CredentialVersion string          `json:"credentialVersion"`
	Check             *PrincipalCheck `json:"check,omitempty"`
}

// CheckWindow is one raw limit window a host read: the share used and when it resets.
type CheckWindow struct {
	ID            string     `json:"id"`
	UsedPercent   float64    `json:"usedPercent"`
	ResetsAt      *time.Time `json:"resetsAt,omitempty"`
	WindowMinutes *int       `json:"windowMinutes,omitempty"`
}

// PrincipalCheck is the latest check of a principal's present login. Status is valid, no_login,
// expired, exhausted or error; Code is a safe word. CheckedAt is the host's time of the check and
// ValidAt the Orchestrator's time of the last check the provider answered (absent before any).
// CheckStale tells that the check is older than fifteen minutes by the Orchestrator's clock.
// ExcludedUntil is the balancer's exclusion deadline of the check (absent when it excludes nothing,
// that is for a valid or failed check) and ResetsAt the reset of an exhausted principal's used-up
// general windows; a reader decides "kept out" by ExcludedUntil, not by the windows, which are cut.
type PrincipalCheck struct {
	Status           string        `json:"status"`
	Code             string        `json:"code,omitempty"`
	Windows          []CheckWindow `json:"windows"`
	WindowsTruncated bool          `json:"windowsTruncated,omitempty"`
	CheckedAt        time.Time     `json:"checkedAt"`
	ValidAt          *time.Time    `json:"validAt,omitempty"`
	CheckStale       bool          `json:"checkStale"`
	ExcludedUntil    *time.Time    `json:"excludedUntil,omitempty"`
	ResetsAt         *time.Time    `json:"resetsAt,omitempty"`
}

// Worker is the administrative projection of a main or shared worker. State
// is the host admission state; EnrollmentState is the shared credential state
// and is empty for the main worker.
type Worker struct {
	wire.Header
	HostID           string      `json:"hostId"`
	Kind             string      `json:"kind"`
	DisplayName      string      `json:"displayName"`
	Enabled          bool        `json:"enabled"`
	AllowedProviders []string    `json:"allowedProviders"`
	State            string      `json:"state"`
	EnrollmentState  string      `json:"enrollmentState,omitempty"`
	LastSeenAt       time.Time   `json:"lastSeenAt"`
	Principals       []Principal `json:"principals"`
	// Lifecycle is active or deleting; AccessState is the state of the SSH access
	// (fingerprint_pending, fingerprint_confirmed, key_installing, key_installed, revoked), empty without one.
	Lifecycle   string `json:"lifecycle,omitempty"`
	AccessState string `json:"accessState,omitempty"`
	// ActiveAttempts, LiveWorkSessions and PinnedSessions are the counters the
	// panel shows before a disable: unsettled attempts, live work sessions and
	// agent sessions pinned to the worker. Read and list fill them; a write
	// answer carries the same counters at the time of the write.
	ActiveAttempts   int `json:"activeAttempts"`
	LiveWorkSessions int `json:"liveWorkSessions"`
	PinnedSessions   int `json:"pinnedSessions"`
	// Unloading: new work goes to other workers (D-226 item 8).
	Unloading bool `json:"unloading,omitempty"`
	// Load is the last report of the machine, absent when it never sent one.
	Load *Load `json:"load,omitempty"`
	// PeopleDay and TurnsDay: how many people the worker answered in the last 24 hours and how many turns it took.
	PeopleDay int `json:"peopleDay,omitempty"`
	TurnsDay  int `json:"turnsDay,omitempty"`
}

// Load is what the machine of a worker measured at At; an absent value is one it cannot measure.
type Load struct {
	CPUPercent      *float64  `json:"cpuPercent,omitempty"`
	MemoryTotal     *float64  `json:"memoryTotal,omitempty"`
	MemoryAvailable *float64  `json:"memoryAvailable,omitempty"`
	DiskTotal       *float64  `json:"diskTotal,omitempty"`
	DiskAvailable   *float64  `json:"diskAvailable,omitempty"`
	At              time.Time `json:"at"`
}

// UnloadRequest sends the new work of one worker elsewhere, or returns the worker to the common work.
type UnloadRequest struct {
	wire.Header
	HostID    string `json:"hostId"`
	Unloading bool   `json:"unloading"`
}

// ListRequest asks for every live main and shared worker.
type ListRequest struct {
	wire.Header
}

// ListResponse lists the workers in host order.
type ListResponse struct {
	wire.Header
	Workers []Worker `json:"workers"`
}

// ReadRequest names one worker.
type ReadRequest struct {
	wire.Header
	HostID string `json:"hostId"`
}

// EnabledRequest disables or enables one worker for the named actor.
type EnabledRequest struct {
	wire.Header
	HostID  string `json:"hostId"`
	Enabled bool   `json:"enabled"`
	Actor   string `json:"actor"`
}

// ProvidersRequest replaces the allowed providers of one worker; an empty list allows all.
type ProvidersRequest struct {
	wire.Header
	HostID           string   `json:"hostId"`
	AllowedProviders []string `json:"allowedProviders"`
}

// DeleteRequest deletes one disabled shared worker that holds no session or attempt, for the named actor.
// What the deletion does depends on its SSH access. An installed key waits for an uninstall job that cleans
// the machine first. A pending fingerprint, and a key that was never installed, are deleted at once. A
// confirmed fingerprint is deleted at once after the Orchestrator proved that its key does not log in on the
// machine (its line is removed first when the key still logs in); when that cannot be proved the delete is
// refused with the SSH code of the failure. A key being installed, or a revoked access, is refused with the
// bad_state code.
type DeleteRequest struct {
	wire.Header
	HostID string `json:"hostId"`
	Actor  string `json:"actor"`
}

// DeleteResponse answers a delete. Deleted is true when the worker is gone at once. Otherwise Job is the job
// the deletion waits for: the uninstall of an installed key, or an install or update that is stopping first.
// The job is read with the job-read route and reports its state, kind and safe code.
type DeleteResponse struct {
	wire.Header
	HostID  string       `json:"hostId"`
	Deleted bool         `json:"deleted"`
	Job     *JobResponse `json:"job,omitempty"`
}
