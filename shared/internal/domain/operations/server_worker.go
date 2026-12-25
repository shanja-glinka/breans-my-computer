package operations

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// HostTTL is how long after its last contact a host still counts as online;
// it is the Orchestrator's default HostTTL. The snapshot and the worker list
// derive their online mark from it, never from the browser's clock.
const HostTTL = 60 * time.Second

// Kinds of a server worker the panel manages. A personal machine is the owner's
// own and is never listed (D-92 item 7).
const (
	ServerWorkerMain   = "main"
	ServerWorkerShared = "shared"
)

// Providers a worker may be allowed to run, spelled as the Orchestrator stores them.
const (
	ProviderCodex  = "codex"
	ProviderClaude = "claude"
)

// Bounds of the server worker list (IMPL-059 B9a); the BFF budget assumes the same figures.
const (
	MaxServerWorkers          = 64
	MaxServerWorkerPrincipals = 8
	// MaxCheckWindows is how many limit windows one principal's check shows (IMPL-059 B12, L3); a
	// longer list is cut with the truncation mark set.
	MaxCheckWindows = 8
	// MaxServerWorkerWindows is how many check windows the whole worker list publishes. A nested
	// list of 64 workers x 8 principals x 8 windows (4096) would not fit the edge's selection
	// budget of 2100, so the windows are one flat list of this size; the BFF budget declares the
	// same figure.
	MaxServerWorkerWindows = 1024
)

// Statuses of a principal's check, as the Orchestrator words them (IMPL-059 B12). "valid" means
// the provider answered for the login; "error" is every other outcome, including no answer.
const (
	CheckValid     = "valid"
	CheckNoLogin   = "no_login"
	CheckExpired   = "expired"
	CheckExhausted = "exhausted"
	CheckError     = "error"
)

// maxCheckCodeLength bounds the safe word of a check; a longer or unsafe word is dropped.
const maxCheckCodeLength = 64

// CheckWindow is one limit window the host read for a principal: the share used and when it
// resets. The Orchestrator keeps the raw windows; none of them is a judgement.
type CheckWindow struct {
	ID            string     `json:"id"`
	UsedPercent   float64    `json:"usedPercent"`
	ResetsAt      *time.Time `json:"resetsAt"`
	WindowMinutes *int       `json:"windowMinutes"`
}

// PrincipalCheck is the latest check of a principal's present login (IMPL-059 B12). It exists
// only for the current login version, so a principal without one is "not checked", never failed.
// CheckedAt is the host's time of the check and ValidAt the Orchestrator's time of the last check
// the provider answered, absent before any ("no answer since …"). Stale is the Orchestrator's own
// verdict that the check is older than fifteen minutes: the browser's clock decides nothing.
// ExcludedUntil is the balancer's exclusion deadline the Orchestrator stored with the check, absent
// when the check excludes nothing; ResetsAt is the reset of the used-up general windows of an
// exhausted check. Readiness is decided by ExcludedUntil, never by which windows survived the cut
// to [MaxCheckWindows] (B12b).
type PrincipalCheck struct {
	Status           string        `json:"status"`
	Code             string        `json:"code"`
	Windows          []CheckWindow `json:"windows"`
	WindowsTruncated bool          `json:"windowsTruncated"`
	CheckedAt        time.Time     `json:"checkedAt"`
	ValidAt          *time.Time    `json:"validAt"`
	Stale            bool          `json:"stale"`
	ExcludedUntil    *time.Time    `json:"excludedUntil"`
	ResetsAt         *time.Time    `json:"resetsAt"`
}

// PublishedCheck applies the rules of the published check: a status outside the closed set reads
// as "error" (a newer Orchestrator must not make the panel claim a login is valid), the safe code
// keeps only lower-case words, digits and underscores, and at most [MaxCheckWindows] windows are
// kept with WindowsTruncated set when more were cut. The check is not modified; nil stays nil.
func PublishedCheck(check *PrincipalCheck) *PrincipalCheck {
	if check == nil {
		return nil
	}
	out := *check
	switch out.Status {
	case CheckValid, CheckNoLogin, CheckExpired, CheckExhausted, CheckError:
	default:
		out.Status = CheckError
	}
	if !safeCheckCode(out.Code) {
		out.Code = ""
	}
	windows := check.Windows
	if len(windows) > MaxCheckWindows {
		windows, out.WindowsTruncated = windows[:MaxCheckWindows], true
	}
	out.Windows = slices.Clone(windows)
	if out.Windows == nil {
		out.Windows = []CheckWindow{}
	}
	return &out
}

func safeCheckCode(code string) bool {
	if len(code) > maxCheckCodeLength {
		return false
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

// Errors of the server worker administration. Each names one cause so the panel can
// say what to do; none carries a host, a machine or a credential detail.
var (
	// ErrWorkerNotFound means the worker is unknown, deleted or not a main or shared one.
	ErrWorkerNotFound = errors.New("server worker not found")
	// ErrWorkerNotEnrolled means a shared worker's machine has not connected, so it cannot be enabled.
	ErrWorkerNotEnrolled = errors.New("server worker is not enrolled")
	// ErrWorkerNotDisabled means the worker must be disabled first.
	ErrWorkerNotDisabled = errors.New("server worker must be disabled first")
	// ErrNoOtherWorker means the worker alone serves a provider, so its new work would have nowhere to go.
	ErrNoOtherWorker = errors.New("no other server worker can take the work")
	// ErrWorkerInUse means the worker still holds sessions or attempts.
	ErrWorkerInUse = errors.New("server worker is still in use")
	// ErrWorkerNotDeletable means the worker is not a shared one.
	ErrWorkerNotDeletable = errors.New("server worker cannot be deleted")
	// ErrWorkerDeleting means the worker's machine is being cleaned and the worker deleted, so it
	// cannot be enabled, connected or changed.
	ErrWorkerDeleting = errors.New("server worker is being deleted")
	// ErrWorkerHasAccess means the worker's machine was prepared by the Orchestrator over SSH, so
	// it is deleted by the cleanup of its machine, not by a plain delete.
	ErrWorkerHasAccess = errors.New("server worker has ssh access")
	// ErrWorkerDisabled means a subscription of a disabled worker cannot be started.
	ErrWorkerDisabled = errors.New("server worker is disabled")
	// ErrInvalidArgument means the request names no worker or an invalid provider list.
	ErrInvalidArgument = errors.New("invalid argument")
)

// ServerWorkerPrincipal is one provider subscription of a worker. The credential
// itself, its version and the account never reach this view: CredentialSaved only
// says that a login is stored; Check says whether it works, from the worker's own check of
// that login (nil when no check of the current login exists). AuthMode is the sign-in mode
// of the binding ("cli_login" waits for a login); it is not part of the published view.
type ServerWorkerPrincipal struct {
	ID              string          `json:"id"`
	Provider        string          `json:"provider"`
	State           string          `json:"state"`
	AuthMode        string          `json:"authMode"`
	CredentialSaved bool            `json:"credentialSaved"`
	Check           *PrincipalCheck `json:"check"`
	// CredentialVersion is the login version the subscription runs on. The platform routes bind a run
	// to it, so the live registry carries it; it is never published to the panel (IMPL-059 D9).
	CredentialVersion string `json:"-"`
}

// LoginRequired reports whether the binding is a CLI login that has none saved yet,
// so it cannot take work until an administrator signs it in.
func (p ServerWorkerPrincipal) LoginRequired() bool {
	return p.AuthMode == "cli_login" && !p.CredentialSaved
}

// WorkerPrincipalRef is one subscription found in the live worker registry together
// with the worker that owns it. A command on the subscription is addressed to that worker.
type WorkerPrincipalRef struct {
	WorkerID  string
	Principal ServerWorkerPrincipal
}

// ServerWorker is a main or shared host worker as an administrator manages it.
// AllowedProviders is never empty: the store's empty list means every provider and
// is returned as the full list. Online is computed from LastSeenAt and [HostTTL].
type ServerWorker struct {
	ID               string   `json:"id"`
	Kind             string   `json:"kind"`
	DisplayName      string   `json:"displayName"`
	Enabled          bool     `json:"enabled"`
	AllowedProviders []string `json:"allowedProviders"`
	State            string   `json:"state"`
	EnrollmentState  string   `json:"enrollmentState"`
	// Lifecycle is active or deleting; AccessState is the state of the SSH access (empty without one).
	// Both come from the Orchestrator's projection (IMPL-059 B9c2).
	Lifecycle   string                  `json:"lifecycle"`
	AccessState string                  `json:"accessState"`
	Online      bool                    `json:"online"`
	LastSeenAt  *time.Time              `json:"lastSeenAt"`
	Principals  []ServerWorkerPrincipal `json:"principals"`
	// ActiveAttempts, LiveWorkSessions and PinnedSessions are what a disable
	// interrupts or makes unavailable; the confirmation shows them.
	ActiveAttempts   int `json:"activeAttempts"`
	LiveWorkSessions int `json:"liveWorkSessions"`
	PinnedSessions   int `json:"pinnedSessions"`
	// Unloading: new work goes to the other servers, what is tied to this one stays with it (D-226 item 8).
	Unloading bool `json:"unloading"`
	// Load is what the machine reported last; nil when its program does not report.
	Load *WorkerLoad `json:"load"`
	// PeopleDay and TurnsDay: how many people the server answered in the last 24 hours and how many turns it took.
	PeopleDay int `json:"peopleDay"`
	TurnsDay  int `json:"turnsDay"`
}

// WorkerLoad is one measurement of the machine of a server worker; nil means that the machine cannot measure the value.
type WorkerLoad struct {
	CPUPercent      *float64  `json:"cpuPercent"`
	MemoryTotal     *float64  `json:"memoryTotal"`
	MemoryAvailable *float64  `json:"memoryAvailable"`
	DiskTotal       *float64  `json:"diskTotal"`
	DiskAvailable   *float64  `json:"diskAvailable"`
	At              time.Time `json:"at"`
}

// ServerWorkerList is the bounded list of workers; Truncated names the families
// cut to [MaxServerWorkers] and [MaxServerWorkerPrincipals], so the panel says it
// shows a partial list instead of a complete one.
type ServerWorkerList struct {
	Workers   []ServerWorker `json:"workers"`
	Truncated []string       `json:"truncated"`
}

// PublishedServerWorker applies the rules of the published view that do not depend on
// the clock: only main and shared workers, a display name that falls back to the id, a
// provider list that is never empty, and subscriptions of the known providers
// without withdrawn ones, ordered by provider and id. It is the one composition both the
// worker list and the availability list are drawn from, so a subscription a card shows is
// one the availability switch knows. The row is not modified.
func PublishedServerWorker(row ServerWorker) (ServerWorker, bool) {
	if row.Kind != ServerWorkerMain && row.Kind != ServerWorkerShared {
		return ServerWorker{}, false
	}
	worker := row
	if strings.TrimSpace(worker.DisplayName) == "" {
		worker.DisplayName = worker.ID
	}
	allowed := make([]string, 0, len(row.AllowedProviders))
	for _, provider := range AllProviders() {
		if slices.Contains(row.AllowedProviders, provider) {
			allowed = append(allowed, provider)
		}
	}
	if len(allowed) == 0 {
		allowed = AllProviders()
	}
	worker.AllowedProviders = allowed
	worker.Principals = make([]ServerWorkerPrincipal, 0, len(row.Principals))
	for _, p := range row.Principals {
		if p.State == "withdrawn" || !ValidProvider(p.Provider) {
			continue
		}
		p.Check = PublishedCheck(p.Check)
		worker.Principals = append(worker.Principals, p)
	}
	slices.SortStableFunc(worker.Principals, func(a, b ServerWorkerPrincipal) int {
		if c := strings.Compare(a.Provider, b.Provider); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return worker, true
}

// CompareServerWorkers orders workers as the panel lists them: main workers first, then by
// name without case, then by id.
func CompareServerWorkers(a, b ServerWorker) int {
	if a.Kind != b.Kind {
		if a.Kind == ServerWorkerMain {
			return -1
		}
		if b.Kind == ServerWorkerMain {
			return 1
		}
	}
	if c := strings.Compare(strings.ToLower(a.DisplayName), strings.ToLower(b.DisplayName)); c != 0 {
		return c
	}
	return strings.Compare(a.ID, b.ID)
}

// BoundServerWorkers orders workers with [CompareServerWorkers] and cuts them to
// [MaxServerWorkers] workers of at most [MaxServerWorkerPrincipals] subscriptions each. The
// workers must already be composed by [PublishedServerWorker] (subscriptions filtered and
// ordered), so the cut keeps the same ones everywhere. The limit windows of the checks of the
// kept subscriptions are then held to [MaxServerWorkerWindows] in all, in list order: the first
// subscriptions keep their windows and a subscription cut short has WindowsTruncated set.
// Truncated names the cut families, "workers" before "principals" before "windows"; the principal
// cut is judged over every worker before the worker cut, and "windows" also names a subscription
// that arrived with more than [MaxCheckWindows]. The input slice and its workers are not modified.
func BoundServerWorkers(workers []ServerWorker) (bounded []ServerWorker, truncated []string) {
	bounded = slices.Clone(workers)
	truncated = []string{}
	principalsCut := false
	for i := range bounded {
		if len(bounded[i].Principals) > MaxServerWorkerPrincipals {
			bounded[i].Principals = bounded[i].Principals[:MaxServerWorkerPrincipals:MaxServerWorkerPrincipals]
			principalsCut = true
		}
	}
	slices.SortStableFunc(bounded, CompareServerWorkers)
	if len(bounded) > MaxServerWorkers {
		bounded = bounded[:MaxServerWorkers]
		truncated = append(truncated, "workers")
	}
	if principalsCut {
		truncated = append(truncated, "principals")
	}
	if boundCheckWindows(bounded) {
		truncated = append(truncated, "windows")
	}
	return bounded, truncated
}

// boundCheckWindows holds the windows of all checks to [MaxServerWorkerWindows], first come first
// kept, and reports whether any subscription published fewer windows than it was given, or carries
// a check that arrived already truncated ([PrincipalCheck].WindowsTruncated). A subscription it
// changes gets its own copy of the list and the check, so the caller's rows stay as they were.
func boundCheckWindows(workers []ServerWorker) (cut bool) {
	remaining := MaxServerWorkerWindows
	for i := range workers {
		principals := slices.Clone(workers[i].Principals)
		for j := range principals {
			check := principals[j].Check
			if check == nil {
				continue
			}
			keep := min(len(check.Windows), remaining)
			remaining -= keep
			cut = cut || check.WindowsTruncated
			if keep < len(check.Windows) {
				shortened := *check
				shortened.Windows, shortened.WindowsTruncated = slices.Clone(check.Windows[:keep]), true
				principals[j].Check = &shortened
				cut = true
			}
		}
		workers[i].Principals = principals
	}
	return cut
}

// AllProviders is the allowed-provider list that the store's empty list stands for.
func AllProviders() []string { return wire.RuntimeExecutors() }

// ValidProvider reports whether provider is one a worker may be allowed to run.
func ValidProvider(provider string) bool {
	return provider == ProviderCodex || provider == ProviderClaude || wire.APIExecutor(provider)
}
