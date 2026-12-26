// Package personalv1 contains bounded machine enrollment contracts; it exposes no execution endpoint.
package personalv1

import (
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Private contract routes separate Core owner authorization from machine proof.
const (
	RouteClass    = "personal_worker_control"
	ChallengePath = wire.MachinePathPrefix + "personal-workers:challenge"
	EnrollPath    = wire.MachinePathPrefix + "personal-workers:enroll"
	StatePath     = wire.MachinePathPrefix + "personal-workers:state"
	// ConsentPath records the owner's later «use my sign-in» for an own computer (D-165 item 1), through trusted Core.
	ConsentPath = wire.MachinePathPrefix + "personal-workers:consent-login"
	ReadPath    = wire.MachinePathPrefix + "personal-workers:read"
	// ListPath pages one authenticated owner's machines through trusted Core.
	ListPath = wire.MachinePathPrefix + "personal-workers:list"
	// ProvidersPath replaces the provider set of an own computer through trusted Core (D-173).
	ProvidersPath = wire.MachinePathPrefix + "personal-workers:providers"
	// ScopePath is read by the computer's own program to learn the providers it is approved for now (D-173).
	ScopePath = wire.MachinePathPrefix + "personal/scope"
	// ArtifactPath is the assignment-scoped host byte proxy, authenticated as a host request.
	ArtifactPath = wire.MachinePathPrefix + "personal-workers/artifacts:fetch"
)

// Scope is an authenticated owner's approved machine boundary; it grants no model subscription.
//
// Executors, when present, is the set of executors the machine runs (IMPL-067 B7b): two or more, led by Executor, with
// Principals parallel to it. It is absent for a machine of one executor, which is every machine enrolled before sets, so a
// reader that predates the field sees the machine's first executor and nothing wider.
type Scope struct {
	OwnerID     string   `json:"ownerId"`
	ContainerID string   `json:"containerId"`
	Executor    string   `json:"executor"`
	Executors   []string `json:"executors,omitempty"`
	Principals  []string `json:"principals"`
	MaxActive   int32    `json:"maxActive"`
}

// ExecutorSet returns the executors the scope covers: Executors, or the one Executor of a scope without a set. A scope
// with neither covers none.
func (s Scope) ExecutorSet() []string {
	if len(s.Executors) > 0 {
		return slices.Clone(s.Executors)
	}
	if s.Executor == "" {
		return nil
	}
	return []string{s.Executor}
}

// PrincipalFor returns the one principal a run of the executor uses on the machine: the only principal of a scope of
// one executor, or the principal parallel to the executor in a set. False when the scope does not cover the executor or
// does not name exactly one principal for it.
func (s Scope) PrincipalFor(executor string) (string, bool) {
	if executor == "" {
		return "", false
	}
	if len(s.Executors) == 0 {
		if executor != s.Executor || len(s.Principals) != 1 || s.Principals[0] == "" {
			return "", false
		}
		return s.Principals[0], true
	}
	i := slices.Index(s.Executors, executor)
	if i < 0 || len(s.Principals) != len(s.Executors) || s.Principals[i] == "" {
		return "", false
	}
	return s.Principals[i], true
}

// ChallengeRequest is accepted only from Core after owner/container/credential checks.
type ChallengeRequest struct {
	wire.Header
	HostID    string `json:"hostId"`
	Scope     Scope  `json:"scope"`
	PublicKey []byte `json:"publicKey"`
}

// ChallengeResponse carries the one-time approval for exactly this owner and public key.
type ChallengeResponse struct {
	wire.Header
	ID        string    `json:"id"`
	Token     string    `json:"token"`
	HostID    string    `json:"hostId"`
	OwnerID   string    `json:"ownerId"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// EnrollRequest proves possession of the new machine's exact approved private key.
type EnrollRequest struct {
	wire.Header
	ChallengeID string `json:"challengeId"`
	Token       string `json:"token"`
	OwnerID     string `json:"ownerId"`
	HostID      string `json:"hostId"`
	PublicKey   []byte `json:"publicKey"`
	Signature   []byte `json:"signature"`
	// OwnLoginConsent is the owner's answer in the terminal to «use my sign-in in Claude/Codex» (D-165 item 1), signed with the
	// rest; a program that never asked omits it, which declines.
	OwnLoginConsent bool `json:"ownLoginConsent,omitempty"`
}

// Worker is a safe projection without credentials, provider keys or pairing token.
type Worker struct {
	// WorkShell is the computer-wide terminal probe result, independent of installed CLIs.
	WorkShell bool `json:"workShell,omitempty"`
	// DisplayName is the host label; Core may override it with the owner's saved computer name.
	DisplayName string `json:"displayName"`
	// OwnLoginConsented is the owner's «use my sign-in» for this computer (D-165 item 1), kept with its enrollment; absent from
	// an Orchestrator that predates it, which a reader takes as not consented.
	OwnLoginConsented bool `json:"ownLoginConsented,omitempty"`
	wire.Header
	HostID     string `json:"hostId"`
	Scope      Scope  `json:"scope"`
	Generation int64  `json:"generation"`
	State      string `json:"state"`
	// CLIVersion is the machine's registered CLI version of its executor;
	// VerifiedVersion is the pinned version the adapter was checked on.
	CLIVersion      string `json:"cliVersion,omitempty"`
	VerifiedVersion string `json:"verifiedVersion,omitempty"`
	// HostState and LastSeenAt are the machine's registered host admission
	// and last contact; Bindings are its registered scope principals. A
	// machine that registered but whose scope principal is absent was refused
	// a binding (for example no allowance group or a blocked CLI).
	HostState  string     `json:"hostState,omitempty"`
	LastSeenAt *time.Time `json:"lastSeenAt,omitempty"`
	Bindings   []Binding  `json:"bindings,omitempty"`
	// Capabilities are the capabilities the machine's host announced for its approved executor (IMPL-067 B4): work folder
	// and mcp:<server>:<tool> names by the grammar of workbridgev1. Empty when none was announced, which is the default of
	// a host that predates them.
	Capabilities []string `json:"capabilities,omitempty"`
	// Program is the update status of the machine's personal program as its host last reported it; nil when the host never
	// reported one (IMPL-059 B15d).
	Program *Program `json:"program,omitempty"`
	// Announcements are what the host registered for each executor of the scope, in the order of its set (IMPL-067 B7b);
	// an executor the host did not announce is absent. CLIVersion, VerifiedVersion and Capabilities stay those of
	// Scope.Executor. Absent from an Orchestrator that predates the field: a reader then knows only Scope.Executor's.
	Announcements []Announcement `json:"announcements,omitempty"`
	// Work is what the computer can do for a Work now, judged by the Orchestrator (IMPL-119, D-221 item 6); nil from an Orchestrator
	// that predates the field.
	Work *WorkReport `json:"work,omitempty"`
}

// The words of [WorkReport].State; an empty word is not known.
const (
	// WorkLive: the local work core of the computer runs.
	WorkLive = "live"
	// WorkCoreDown: Work is on and its core does not run.
	WorkCoreDown = "core_off"
	// WorkEnabling: the program recorded the owner's choice from the site and waits for a safe moment to start itself again.
	WorkEnabling = "enabling"
	// WorkOff: the owner has not turned Work on.
	WorkOff = "off"
	// WorkOutdated: the program is below the release the server admits, or predates Work.
	WorkOutdated = "outdated"
	// WorkUpdating: the program is below that release and its work core runs: it updates itself, and creations wait for it.
	WorkUpdating = "updating"
	// WorkNoProvider: the computer is connected with its program alone (D-173), so it takes no creation before a provider is connected.
	WorkNoProvider = "no_provider"
)

// WorkReport is what a computer can do for a Work now. CanEnable says that its program takes the owner's command to turn Work on;
// HostGeneration is the registration the report was made with.
type WorkReport struct {
	State          string `json:"state,omitempty"`
	CanEnable      bool   `json:"canEnable,omitempty"`
	HostGeneration int64  `json:"hostGeneration,omitempty"`
}

// Announcement is what a machine's host registered for one executor of its scope: the CLI version, the pinned version
// its adapter was checked on, and the capabilities by the grammar of workbridgev1, empty when none can be trusted.
type Announcement struct {
	Executor        string   `json:"executor"`
	CLIVersion      string   `json:"cliVersion,omitempty"`
	VerifiedVersion string   `json:"verifiedVersion,omitempty"`
	Capabilities    []string `json:"capabilities,omitempty"`
}

// Program is the update status of a machine's personal program: its state and reason from the closed lists the host sends,
// when the state began on the host (Since), and when the Orchestrator accepted the report (ObservedAt).
type Program struct {
	// Desktop contains the independently checked desktop capabilities.
	Desktop *DesktopState `json:"desktop,omitempty"`
	// CLI reports the managed copy or a bounded PATH fallback reason for each executor (D-152).
	CLI []wire.CLICopyStatus `json:"cli,omitempty"`
	// Providers are the reasons the host gave for executors it does not announce (IMPL-077 G11); absent from an
	// Orchestrator or a host that predates them.
	Providers []wire.ProviderIssue `json:"providers,omitempty"`
	// Logins are the provider logins of the program (IMPL-084 D-192); absent from an Orchestrator or a host that predates them.
	Logins     wire.ProviderLogins `json:"logins,omitempty"`
	State      string              `json:"state"`
	Reason     string              `json:"reason,omitempty"`
	Since      time.Time           `json:"since"`
	ObservedAt time.Time           `json:"observedAt"`
}

// Binding is one registered principal of a machine's scope, without credentials.
type Binding struct {
	ID                string `json:"id"`
	Provider          string `json:"provider"`
	AuthMode          string `json:"authMode"`
	CredentialVersion string `json:"credentialVersion"`
	State             string `json:"state"`
	// Executors are the executors the allowance group of the principal serves, sorted, as the Orchestrator judges a login
	// by (IMPL-067 B5). The list is complete or absent: a group that serves more than MaxBindingExecutors is sent as none
	// rather than cut, since a cut list would read as a true list that lacks an executor the group serves. A principal's
	// provider name is not an executor name. An absent list, from an Orchestrator that predates the field or for a group
	// beyond the bound, is taken by a reader as unknown, never as "serves nothing".
	Executors []string `json:"executors,omitempty"`
}

// MaxBindingExecutors is the most executors a group may serve for its principal's Binding to list them.
const MaxBindingExecutors = 32

// MaxPersonalExecutors bounds the executors one machine scope may name. The Orchestrator checks a scope against it, and Core
// and the gateway budget by it through the authoring rules (IMPL-076, D-161); it lives in this contract so that neither has to
// import the Orchestrator's domain.
const MaxPersonalExecutors = 8

// StateRequest drains, revokes or reconnects a worker for its authenticated owner.
type StateRequest struct {
	wire.Header
	OwnerID string `json:"ownerId"`
	HostID  string `json:"hostId"`
	State   string `json:"state"`
}

// ConsentRequest records the named owner's «use my sign-in» for one own computer through trusted Core (D-165 item 1).
type ConsentRequest struct {
	wire.Header
	OwnerID string `json:"ownerId"`
	HostID  string `json:"hostId"`
}

// ProvidersRequest replaces the approved provider set of one own computer (D-173). Scope is the whole new scope, derived by
// Core from the owner's choice; the Orchestrator keeps the owner, container and concurrency of the stored scope and refuses
// a change of any of them.
type ProvidersRequest struct {
	wire.Header
	OwnerID string `json:"ownerId"`
	HostID  string `json:"hostId"`
	Scope   Scope  `json:"scope"`
}

// ScopeResponse is what a computer's program reads to start with the providers it is approved for (D-173): the executor set
// of its scope, empty for a computer connected with its program alone, and the owner's control state.
type ScopeResponse struct {
	wire.Header
	Executors []string `json:"executors"`
	State     string   `json:"state"`
}

// ReadRequest gets only the named owner's safe projection through trusted Core.
type ReadRequest struct {
	wire.Header
	OwnerID string `json:"ownerId"`
	HostID  string `json:"hostId"`
}

// MaxListLimit bounds one owner machine page.
const MaxListLimit = 100

// ListRequest pages only the named owner's safe projections in host order,
// strictly after AfterHostID; an empty AfterHostID starts from the first host.
type ListRequest struct {
	wire.Header
	OwnerID     string `json:"ownerId"`
	AfterHostID string `json:"afterHostId"`
	Limit       int    `json:"limit"`
}

// ListResponse is one bounded owner page; HasNextPage reports further hosts.
type ListResponse struct {
	wire.Header
	Workers     []Worker `json:"workers"`
	HasNextPage bool     `json:"hasNextPage"`
}

// ArtifactRequest names one included media item of a current assignment, never an arbitrary URL.
type ArtifactRequest struct {
	wire.Header
	AttemptID string `json:"attemptId"`
	Fence     int64  `json:"fence"`
	MediaID   string `json:"mediaId"`
	MaxBytes  int64  `json:"maxBytes"`
}

// SignInNoticesPath carries only login times and device labels to an approved host.
const SignInNoticesPath = wire.MachinePathPrefix + "personal/sign-in-notices"

// SignInNotice is safe for the computer's notification centre. ID is unrelated to the login credential.
type SignInNotice struct {
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	Device string    `json:"device"`
}

// SignInNotices is a bounded list for offline catch-up.
type SignInNotices struct {
	wire.Header
	Items []SignInNotice `json:"items"`
}
