// Package operations defines the redacted server-management read model.
//
// Every fact carries its own owner, observation time and quality (SM-A01,
// SM-A03): process state, application readiness, credential state, provider
// allowance, product admission and observation freshness are separate axes
// and are never folded into one boolean "online". A missing source keeps the
// last successful value with a stale mark instead of writing zero.
package operations

import (
	"errors"
	"time"
)

// ErrUnavailable means that an operation is not enabled for this deployment.
var ErrUnavailable = errors.New("operation unavailable")

// ErrConfirmation means that a confirmation expired, was consumed, or belongs to another actor.
var ErrConfirmation = errors.New("invalid confirmation")

// Readiness values of an application probe (SM-A03 hysteresis).
const (
	ReadinessHealthy    = "healthy"
	ReadinessUnhealthy  = "unhealthy"
	ReadinessSuspect    = "suspect"
	ReadinessRecovering = "recovering"
	ReadinessUnknown    = "unknown"
)

// Process states of a supervised instance; unknown when no supervisor
// inventory could be read at all.
const (
	ProcessOnline  = "online"
	ProcessStopped = "stopped"
	ProcessMissing = "missing"
	ProcessUnknown = "unknown"
)

// Freshness of the last successful observation of an object.
const (
	FreshnessFresh = "fresh"
	FreshnessStale = "stale"
	FreshnessNone  = "none"
)

// Source states of a collector.
const (
	SourceOK       = "ok"
	SourceError    = "error"
	SourceTimeout  = "timeout"
	SourceDisabled = "disabled"
	SourcePending  = "pending"
)

// Metric is an optional measured host value; nil means unsupported or unavailable.
type Metric struct {
	Name  string   `json:"name"`
	Value *float64 `json:"value"`
	Unit  string   `json:"unit"`
}

// ProcessStats is the supervisor-level view of one instance birth; a nil
// value is unmeasured, never zero.
type ProcessStats struct {
	PID        int        `json:"pid"`
	RSSBytes   *float64   `json:"rssBytes"`
	CPUPercent *float64   `json:"cpuPercent"`
	StartedAt  *time.Time `json:"startedAt"`
}

// Service describes a declared component with its independent state axes.
// Status keeps the archived three-valued readiness for the Telegram bot and
// older readers; Readiness carries the hysteresis-aware value.
type Service struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	CanRestart bool   `json:"canRestart"`
	// Kind is service, storage, worker or external.
	Kind string `json:"kind"`
	// Role groups the flows projection: ingress, gateway, domain, execution, storage.
	Role string `json:"role"`
	// Supervisor is pm2, systemd, external or unknown.
	Supervisor string `json:"supervisor"`
	// Version is the running or build version when a source reported one.
	Version string `json:"version"`
	// Endpoint is a safe display address: loopback host:port, a path or a bot name.
	Endpoint     string        `json:"endpoint"`
	ProcessState string        `json:"processState"`
	Readiness    string        `json:"readiness"`
	Freshness    string        `json:"freshness"`
	Optional     bool          `json:"optional"`
	Reason       string        `json:"reason"`
	ObservedAt   *time.Time    `json:"observedAt"`
	Process      *ProcessStats `json:"process"`
}

// Dependency is a typed declared link between two services in the direction
// of the protocol client. Observed traffic is not claimed without evidence.
type Dependency struct {
	Source   string `json:"source"`
	Target   string `json:"target"`
	Protocol string `json:"protocol"`
	// Evidence is declared or observed.
	Evidence string `json:"evidence"`
	// Status is ok, broken or unknown, derived only from the target readiness.
	Status string `json:"status"`
	// Primary links form the default flows projection; secondary ones appear on selection.
	Primary bool `json:"primary"`
}

// Executor is a pinned CLI announced by a host worker.
type Executor struct {
	Name       string `json:"name"`
	CLIVersion string `json:"cliVersion"`
	// Route is the last startup check: ok, blocked, unavailable or unknown.
	Route string `json:"route"`
}

// Principal is an Orchestrator projection of one account binding on a host.
type Principal struct {
	ID                string `json:"id"`
	Provider          string `json:"provider"`
	AuthMode          string `json:"authMode"`
	GroupID           string `json:"groupId"`
	CredentialVersion string `json:"credentialVersion"`
	State             string `json:"state"`
}

// Host is a registered host worker as the Orchestrator sees it, with the
// same TTL rule the scheduler applies.
type Host struct {
	ID         string     `json:"id"`
	Version    string     `json:"version"`
	State      string     `json:"state"`
	LastSeenAt *time.Time `json:"lastSeenAt"`
	// Online is derived at publish time from LastSeenAt and the scheduler's
	// host TTL; ObservedAt and Freshness say how old the projection is.
	Online          bool        `json:"online"`
	ObservedAt      *time.Time  `json:"observedAt"`
	Freshness       string      `json:"freshness"`
	Fake            bool        `json:"fake"`
	Isolated        bool        `json:"isolated"`
	Executors       []Executor  `json:"executors"`
	Principals      []Principal `json:"principals"`
	ActiveAttempts  int         `json:"activeAttempts"`
	UnknownAttempts int         `json:"unknownAttempts"`
	// Personal marks an owner's machine (IMPL-046); it never serves the
	// platform resource of other users.
	Personal bool `json:"personal,omitempty"`
	// Kind is main or shared; empty when the Orchestrator predates the field.
	// It decides which principals an administrator may log in (B9a) and is
	// not part of the published contract.
	Kind string `json:"-"`
}

// ManagedHost reports whether an administrator manages the host in the panel:
// a main or shared worker, never an owner's personal machine (D-92 item 7). An
// unnamed kind is a main host of an older Orchestrator.
func (h Host) ManagedHost() bool {
	if h.Personal {
		return false
	}
	return h.Kind == "" || h.Kind == ServerWorkerMain || h.Kind == ServerWorkerShared
}

// GroupWindow is the current allowance window of a group with its coverage quality.
type GroupWindow struct {
	Kind          string    `json:"kind"`
	Coverage      string    `json:"coverage"`
	StartsAt      time.Time `json:"startsAt"`
	EndsAt        time.Time `json:"endsAt"`
	CapacityUnits *int64    `json:"capacityUnits"`
	ReservedUnits int64     `json:"reservedUnits"`
	UsedUnits     int64     `json:"usedUnits"`
}

// Group is an allowance group: slots occupied include outcome_unknown attempts.
type Group struct {
	ID           string       `json:"id"`
	Provider     string       `json:"provider"`
	AuthMode     string       `json:"authMode"`
	State        string       `json:"state"`
	SlotCapacity int          `json:"slotCapacity"`
	Occupied     int          `json:"occupied"`
	Unknown      int          `json:"unknown"`
	Window       *GroupWindow `json:"window"`
}

// Queue summarises Orchestrator jobs by state.
type Queue struct {
	Queued          int      `json:"queued"`
	WaitingCapacity int      `json:"waitingCapacity"`
	Running         int      `json:"running"`
	Unknown         int      `json:"unknown"`
	OldestSeconds   *float64 `json:"oldestSeconds"`
	// ObservedAt is nil until the Orchestrator projection was read once:
	// the counters are then unknown, not zero.
	ObservedAt *time.Time `json:"observedAt"`
	Freshness  string     `json:"freshness"`
}

// Window is an authoritative provider quota window, never inferred from token costs.
type Window struct {
	ID               string     `json:"id"`
	UsedPercent      float64    `json:"usedPercent"`
	RemainingPercent float64    `json:"remainingPercent"`
	ResetsAt         *time.Time `json:"resetsAt"`
	WindowMinutes    *int       `json:"windowMinutes"`
}

// ProviderAuthRequired is the reason of an unavailable quota whose provider refused
// the login (IMPL-058). The provider's own text never leaves its owner.
const ProviderAuthRequired = "auth_required"

// ProviderNoWindows is the reason of an available provider whose answer named no limit window
// (IMPL-059 D11). The login answered, so the provider is available; the reason keeps that answer
// apart from a failed probe, which is unavailable with its own reason.
const ProviderNoWindows = "no_windows"

// Provider distinguishes unavailable data from an available, measured quota.
type Provider struct {
	ID         string    `json:"id"`
	Status     string    `json:"status"`
	Source     string    `json:"source"`
	ObservedAt time.Time `json:"observedAt"`
	Reason     string    `json:"reason"`
	Windows    []Window  `json:"windows"`
}

// HostResources are the host-level samples; nil means the file or counter
// is not supported on this platform.
type HostResources struct {
	CPUCount        int        `json:"cpuCount"`
	CPUPercent      *float64   `json:"cpuPercent"`
	Load1           *float64   `json:"load1"`
	Load5           *float64   `json:"load5"`
	Load15          *float64   `json:"load15"`
	MemoryTotal     *float64   `json:"memoryTotal"`
	MemoryAvailable *float64   `json:"memoryAvailable"`
	SwapTotal       *float64   `json:"swapTotal"`
	SwapUsed        *float64   `json:"swapUsed"`
	NetRxBytesPerS  *float64   `json:"netRxBytesPerSecond"`
	NetTxBytesPerS  *float64   `json:"netTxBytesPerSecond"`
	UptimeSeconds   *float64   `json:"uptimeSeconds"`
	ObservedAt      *time.Time `json:"observedAt"`
}

// Mount is one real filesystem, never a bind mount summed twice.
type Mount struct {
	Path           string   `json:"path"`
	Filesystem     string   `json:"filesystem"`
	TotalBytes     *float64 `json:"totalBytes"`
	AvailableBytes *float64 `json:"availableBytes"`
	InodesTotal    *float64 `json:"inodesTotal"`
	InodesFree     *float64 `json:"inodesFree"`
}

// PostgresStats are read-only PostgreSQL 11 aggregates of the own database.
type PostgresStats struct {
	Status             string     `json:"status"`
	Reason             string     `json:"reason"`
	Version            string     `json:"version"`
	DatabaseSizeBytes  *float64   `json:"databaseSizeBytes"`
	Connections        *int       `json:"connections"`
	MaxConnections     *int       `json:"maxConnections"`
	ActiveQueries      *int       `json:"activeQueries"`
	WaitingQueries     *int       `json:"waitingQueries"`
	OldestTransactionS *float64   `json:"oldestTransactionSeconds"`
	Commits            *int64     `json:"commits"`
	Rollbacks          *int64     `json:"rollbacks"`
	Deadlocks          *int64     `json:"deadlocks"`
	Locks              *int       `json:"locks"`
	ObservedAt         *time.Time `json:"observedAt"`
}

// ObjectStorage is the MinIO health projection; bucket usage is not disk usage.
type ObjectStorage struct {
	Status     string     `json:"status"`
	Reason     string     `json:"reason"`
	Endpoint   string     `json:"endpoint"`
	ObservedAt *time.Time `json:"observedAt"`
}

// Point is one sample of a series; a nil value is a gap, not zero.
type Point struct {
	At    time.Time `json:"at"`
	Value *float64  `json:"value"`
}

// Series is a bounded in-memory history of one metric since process start.
type Series struct {
	Metric          string  `json:"metric"`
	Unit            string  `json:"unit"`
	IntervalSeconds int     `json:"intervalSeconds"`
	Points          []Point `json:"points"`
}

// Resources gathers host, mounts, database, object storage and history.
type Resources struct {
	Host     HostResources  `json:"host"`
	Mounts   []Mount        `json:"mounts"`
	Postgres *PostgresStats `json:"postgres"`
	Storage  *ObjectStorage `json:"storage"`
	History  []Series       `json:"history"`
}

// Deployment separates the target commit, the activated release and the
// running binary; a git revision is never presented as the running version.
type Deployment struct {
	TargetRevision  string     `json:"targetRevision"`
	ActiveRevision  string     `json:"activeRevision"`
	RunningRevision string     `json:"runningRevision"`
	Release         string     `json:"release"`
	Run             string     `json:"run"`
	DeployedAt      *time.Time `json:"deployedAt"`
	// Status is succeeded, drift, unknown.
	Status string `json:"status"`
}

// Environment identifies the observed stand.
type Environment struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	HostName string `json:"hostName"`
}

// Attention is one derived reason to look at an object; the axes stay visible next to it.
type Attention struct {
	Code       string `json:"code"`
	Severity   string `json:"severity"`
	EntityKind string `json:"entityKind"`
	EntityID   string `json:"entityId"`
}

// Source reports one collector: overdue or failing collection is not a service outage.
type Source struct {
	ID              string     `json:"id"`
	Status          string     `json:"status"`
	IntervalSeconds int        `json:"intervalSeconds"`
	LastSuccessAt   *time.Time `json:"lastSuccessAt"`
	LastAttemptAt   *time.Time `json:"lastAttemptAt"`
	Error           string     `json:"error"`
}

// Action is one journal entry: an observed state transition or an accepted
// command with its phase. The journal lives in process memory until the
// durable command journal of M3.
type Action struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Code       string    `json:"code"`
	EntityKind string    `json:"entityKind"`
	EntityID   string    `json:"entityId"`
	Actor      string    `json:"actor"`
	Phase      string    `json:"phase"`
	Detail     string    `json:"detail"`
	At         time.Time `json:"at"`
}

// Snapshot contains only operator-safe data from this application's host.
// It is immutable once published; StructuralVersion changes only when nodes,
// links or grouping change, ObservationVersion on every sample.
type Snapshot struct {
	ObservedAt         time.Time    `json:"observedAt"`
	Metrics            []Metric     `json:"metrics"`
	Services           []Service    `json:"services"`
	Revision           string       `json:"revision"`
	SnapshotID         string       `json:"snapshotId"`
	StructuralVersion  int64        `json:"structuralVersion"`
	ObservationVersion int64        `json:"observationVersion"`
	Environment        Environment  `json:"environment"`
	Dependencies       []Dependency `json:"dependencies"`
	Hosts              []Host       `json:"hosts"`
	Groups             []Group      `json:"groups"`
	Queue              Queue        `json:"queue"`
	Resources          Resources    `json:"resources"`
	Deployment         Deployment   `json:"deployment"`
	Attention          []Attention  `json:"attention"`
	Sources            []Source     `json:"sources"`
	Actions            []Action     `json:"actions"`
	// Truncated names the families cut to their published bound; the UI
	// says the projection is partial instead of claiming completeness.
	Truncated []string `json:"truncated"`
}

// Published bounds of the plain arrays of a snapshot (spec 03 §4); the BFF
// budget assumes the same figures.
const (
	MaxServices     = 20
	MaxDependencies = 32
	MaxHosts        = 8
	MaxPrincipals   = 8
	MaxExecutors    = 4
	MaxGroups       = 4
	MaxMounts       = 16
	MaxAttention    = 32
	MaxSources      = 8
	MaxSeries       = 6
	MaxPoints       = 120
)

// Confirmation is a short-lived actor-bound request, invalidated by an API restart.
type Confirmation struct {
	ID        string    `json:"id"`
	ServiceID string    `json:"serviceId"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// Result records command completion separately from successful service recovery.
type Result struct {
	ServiceID   string    `json:"serviceId"`
	Status      string    `json:"status"`
	CompletedAt time.Time `json:"completedAt"`
}

// AuthChallenge is what the requesting operator sees during a login
// (SM-A11 step 4): the provider URL and one-time code of the official CLI.
// It is never journaled and is released to the requesting actor only.
type AuthChallenge struct {
	VerificationURL string     `json:"verificationUrl"`
	UserCode        string     `json:"userCode"`
	ExpiresAt       *time.Time `json:"expiresAt"`
	NeedsInput      bool       `json:"needsInput"`
}

// AuthSession is the operations projection of one host login or
// activation command. States follow the host command inbox.
type AuthSession struct {
	ID               string         `json:"id"`
	HostID           string         `json:"hostId"`
	PrincipalID      string         `json:"principalId"`
	Kind             string         `json:"kind"`
	State            string         `json:"state"`
	Reason           string         `json:"reason"`
	RequestedBy      string         `json:"requestedBy"`
	Challenge        *AuthChallenge `json:"challenge"`
	CandidateVersion string         `json:"candidateVersion"`
	AccountLabel     string         `json:"accountLabel"`
	Verified         bool           `json:"verified"`
	// LiveSessions and TurnStarted are read from the command result of an own-computer login (IMPL-059 B10b).
	// They belong to the personal login path only (coregraphql reads the fields directly), so they are
	// left out of the operations JSON contract: no JSON consumer reads them from this type.
	LiveSessions int       `json:"-"`
	TurnStarted  bool      `json:"-"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

// ActivationAck is the committed answer of a credential activation
// (SM-A12 step 2): the binding drains first; the host activates only after
// its attempts settled.
type ActivationAck struct {
	CommandID      string `json:"commandId"`
	ActiveAttempts int    `json:"activeAttempts"`
	Draining       bool   `json:"draining"`
}

// WorkerAck reports committed admission, not a killed process or a model call.
type WorkerAck struct {
	PrincipalID    string `json:"principalId"`
	State          string `json:"state"`
	ActiveAttempts int    `json:"activeAttempts"`
}
