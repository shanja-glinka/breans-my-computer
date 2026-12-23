package orchestration

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// Origin names the domain intent that submitted a job.
type Origin string

// Origins accepted by the intake. OriginFakeGraph exists only for tests and
// is refused unless the fake-graph intake is enabled by configuration.
const (
	OriginCoreTurn         Origin = "core_turn"
	OriginCoreNaming       Origin = "core_naming"
	OriginCoreDigest       Origin = "core_digest"
	OriginCoreProfile      Origin = "core_profile"
	OriginCoreCompaction   Origin = "core_compaction"
	OriginMessengerTask    Origin = "messenger_task"
	OriginInstrumentalTask Origin = "instrumental_task"
	// OriginCoreWork is a run of the owner's local Work core on the owner's own computer (IMPL-067 B3).
	OriginCoreWork Origin = "core_work"
	// OriginCorePoolSetup is a turn of the pool-setup cooperator on a pool draft (IMPL-067 slice 9).
	OriginCorePoolSetup Origin = "core_pool_setup"
	OriginFakeGraph     Origin = "fake_graph"
)

// Valid reports whether o is a known origin.
func (o Origin) Valid() bool {
	switch o {
	case OriginCoreTurn, OriginCoreNaming, OriginCoreDigest, OriginCoreProfile, OriginCoreCompaction, OriginCoreWork, OriginCorePoolSetup, OriginMessengerTask, OriginInstrumentalTask, OriginFakeGraph:
		return true
	}
	return false
}

// Class is the fairness class inside one budget owner's share.
type Class string

// Classes of jobs.
const (
	ClassInteractive Class = "interactive"
	ClassAmbient     Class = "ambient"
	ClassProfile     Class = "profile"
	ClassMessenger   Class = "messenger"
)

// Valid reports whether c is a known class.
func (c Class) Valid() bool {
	return c == ClassInteractive || c == ClassAmbient || c == ClassProfile || c == ClassMessenger
}

// Domain errors of the Orchestrator. Transports map them to wire codes.
var (
	ErrNotFound            = errors.New("orchestration record not found")
	ErrIdempotencyConflict = errors.New("idempotency_conflict")
	ErrStaleEpoch          = errors.New("stale_authority_epoch")
	ErrStaleFence          = errors.New("stale_fence")
	// ErrLeaseLost tells the host of the job's newest attempt that its lease
	// expired (outcome_unknown): it must not extend the lease, but its
	// result, usage or no-send proof still resolves the unknown outcome.
	ErrLeaseLost         = errors.New("lease_lost")
	ErrFakeGraphDisabled = errors.New("fake graph intake disabled")
	ErrInvalid           = errors.New("invalid orchestration request")
	// ErrStaleGeneration refuses a host registration older than the stored
	// one; ErrRegistrationConflict refuses the same generation with another
	// inventory digest (SM-A10 step 4).
	ErrStaleGeneration      = errors.New("stale_registration_generation")
	ErrRegistrationConflict = errors.New("registration_conflict")
	// ErrHostUpdateRequired refuses to disclose work to a host whose release label is not accepted (MIN_HOST_VERSION, D-191 item 2): the
	// host gets no turn and no command until it runs a release the Orchestrator accepts, and the refusal names this reason.
	ErrHostUpdateRequired = errors.New("host_update_required")
	// ErrEffortNotAllowed reports a job asking for a reasoning effort above
	// [orchv1.MaxEffort] (D-74); it is an [ErrInvalid].
	ErrEffortNotAllowed = fmt.Errorf("%w: effort above %q", ErrInvalid, orchv1.MaxEffort)
	ErrNotCancellable   = errors.New("job is not cancellable")
)

// Submission is a validated intake request. Payload carries the prompt and is
// cleared when the job becomes terminal.
type Submission struct {
	// Authority is the immutable origin-resolved route and funding snapshot.
	// Nil is accepted at intake during fixture migration, but cannot route.
	Authority *ProviderAuthority

	Origin            Origin
	OriginIntentID    string
	SpecDigest        []byte
	Spec              json.RawMessage
	Payload           json.RawMessage
	AuthorityEpoch    int64
	BudgetOwnerID     string
	RequesterID       string
	Class             Class
	Executor          string
	Model             string
	Effort            string
	SessionBindingKey string
	// SessionEpoch is the opaque epoch of the agent session (D-92 item 3); a
	// different non-empty epoch unpins the session. Empty keeps the pin.
	SessionEpoch          string
	ProductReservationKey string
	DeadlineAt            time.Time
	EstimatedCost         int64
	GraphID               string
	NodeKey               string
}

// Validate checks the fields every job needs. Effort above [orchv1.MaxEffort]
// requires the versioned Core authority for a private owner-payer personal
// route; every other job is refused with [ErrEffortNotAllowed] (D-74, D-151).
func (s Submission) Validate() error {
	if !s.Origin.Valid() || !s.Class.Valid() || s.OriginIntentID == "" || len(s.SpecDigest) == 0 ||
		s.BudgetOwnerID == "" || s.Executor == "" || s.DeadlineAt.IsZero() || s.EstimatedCost < 0 {
		return ErrInvalid
	}
	if orchv1.EffortAboveMax(s.Effort) && (s.Authority == nil || s.Authority.Runtime == nil ||
		!s.Authority.RequiresRuntimeAuthority() || !s.Authority.Runtime.PersonalRuntimeAuthorized) {
		return ErrEffortNotAllowed
	}
	if s.SessionEpoch != "" && (len(s.SessionEpoch) > MaxSessionEpochBytes || !validSessionEpoch(s.SessionEpoch)) {
		return ErrInvalid
	}
	if s.Authority != nil {
		if s.Authority.Origin != s.Origin.Scope() || s.Authority.IntentID != s.OriginIntentID ||
			s.Authority.RequesterID != s.RequesterID || s.Authority.BudgetOwnerID != s.BudgetOwnerID {
			return ErrInvalid
		}
		if err := s.Authority.Validate(); err != nil {
			return err
		}
		for _, route := range s.Authority.AllowedRoutes {
			if route.Executor != s.Executor || route.Model != s.Model {
				return ErrInvalid
			}
		}
		if s.Authority.RequiresRuntimeAuthority() && (s.Authority.Runtime == nil || s.Authority.Runtime.Executor != s.Executor ||
			s.Authority.Runtime.Model != s.Model || s.Authority.Runtime.Effort != s.Effort) {
			return ErrInvalid
		}
	}
	return nil
}

// Scope is the product domain carried by provider authority; transport origins
// distinguish turn/naming/digest jobs without changing their thread scope.
func (o Origin) Scope() string {
	switch o {
	case OriginMessengerTask:
		return "messenger"
	case OriginInstrumentalTask:
		return "task"
	case OriginFakeGraph:
		return string(o)
	case OriginCoreWork:
		return "work"
	case OriginCorePoolSetup:
		return "pool_draft"
	default:
		if o == OriginCoreTurn || o == OriginCoreNaming || o == OriginCoreDigest || o == OriginCoreProfile || o == OriginCoreCompaction {
			return "thread"
		}
		return ""
	}
}

// FairnessKey is the budget owner: all queues of one person share one weight.
func (s Submission) FairnessKey() string { return s.BudgetOwnerID }

// Job is the stored view of one job.
type Job struct {
	ID              string
	Origin          Origin
	OriginIntentID  string
	SpecDigest      []byte
	State           State
	StateReason     string
	CancelRequested bool
	Result          json.RawMessage
	Error           json.RawMessage
	GraphID         string
	NodeKey         string
	UpdatedAt       time.Time
}

// AttemptState is the state of one dispatch attempt.
type AttemptState string

// Attempt states.
const (
	AttemptReserved       AttemptState = "reserved"
	AttemptPermitPending  AttemptState = "permit_pending"
	AttemptOffered        AttemptState = "offered"
	AttemptDispatching    AttemptState = "dispatching"
	AttemptDispatched     AttemptState = "dispatched"
	AttemptRunning        AttemptState = "running"
	AttemptSucceeded      AttemptState = "succeeded"
	AttemptFailed         AttemptState = "failed"
	AttemptCancelled      AttemptState = "cancelled"
	AttemptNoSend         AttemptState = "no_send"
	AttemptOutcomeUnknown AttemptState = "outcome_unknown"
)

// Attempt is one reservation of provider, slot and session for a job, fenced
// by a strictly increasing number. Only the current fence may change the job.
type Attempt struct {
	ID                    string
	JobID                 string
	AttemptNo             int
	HostID                string
	PrincipalID           string
	Fence                 int64
	State                 AttemptState
	SpecDigest            []byte
	ProductReservationKey string
	BudgetOwnerID         string
	Origin                Origin
	OriginIntentID        string
	SessionKey            string
	Executor, Model       string
	LeaseExpiresAt        time.Time
	// Authority and SelectedRoute are frozen before product admission.
	Authority      *ProviderAuthority
	SelectedRoute  *ProviderRoute
	HostGeneration int64
}

// MaxAttempts bounds retries after proven no-send.
const MaxAttempts = 3

// CodeLoginSwitched is the code of a proven no-send by which a personal computer hands a turn the provider refused before anything
// happened to its next provider login (D-192 item 13). It does not use an ordinary attempt of the job.
const CodeLoginSwitched = "provider_login_switched"

// MaxLoginSwitches bounds the login switches of one job. It equals the most provider logins one executor may hold on a computer
// (providerlogins.MaxLogins), so the circle of logins is ended by the computer, which answers with an error once no other login can run
// the turn; the bound only keeps a computer that keeps answering with a switch from looping.
const MaxLoginSwitches = 8

// CodeLoginsExhausted starts the code of a turn no provider login of a personal computer can run (IMPL-087 F05): "provider_logins_exhausted"
// with the action the logins wait for after a colon (needs_login, needs_billing, no_answer, needs_confirm, disabled, mixed).
const CodeLoginsExhausted = "provider_logins_exhausted"

// codeProviderLimit starts the code of a turn every provider login waits for its limit: "provider_limit:<reset>".
const codeProviderLimit = "provider_limit"

// LoginsExhaustedCode is the code of a turn no provider login can run, for the cause the logins wait for; an empty cause gives the bare code.
func LoginsExhaustedCode(cause string) string {
	if cause == "" {
		return CodeLoginsExhausted
	}
	return CodeLoginsExhausted + ":" + cause
}

// NoSendFinal reports whether a proven no-send with code ends its job instead of offering it again. attempts is the number of attempts the
// job made, this one included; switches is the number of its login switches, this one included when it is one. A login switch ends the job
// only past MaxLoginSwitches; a closed circle of logins (no login can run the turn, or every login waits for its limit) ends it at once,
// since offering it again would only meet the same logins; any other no-send ends it once the attempts that were not login switches reach
// MaxAttempts.
func NoSendFinal(attempts, switches int, code string) bool {
	switch {
	case code == CodeLoginSwitched:
		return switches > MaxLoginSwitches
	case code == CodeLoginsExhausted || strings.HasPrefix(code, CodeLoginsExhausted+":") || strings.HasPrefix(code, codeProviderLimit+":"):
		return true
	}
	return attempts-switches >= MaxAttempts
}

// ProviderBounds keeps product credits, provider tokens, money and elapsed time
// in separate units. An exact monetary bound requires a supported runtime,
// explicit currency and a validated estimate; it is never inferred from credits.
// It contains no credentials; dispatch is checked by the current authority.
type ProviderBounds struct {
	Microcredits    int64  `json:"microcredits"`
	MoneyMicrounits *int64 `json:"moneyMicrounits"`
	Currency        string `json:"currency"`
	InputTokens     int64  `json:"inputTokens"`
	OutputTokens    int64  `json:"outputTokens"`
	MaxInputBytes   int64  `json:"maxInputBytes"`
	DurationMS      int64  `json:"durationMs"`
	Exact           bool   `json:"exact"`
}

// ProviderRoute names one candidate approved by the origin's authoritative
// connection/grant policy. Every generation is independent. Principal identity
// and credential version must match the selected host inventory; a route grants
// neither access to plaintext credentials nor permission to substitute a host,
// provider, account, model or runtime. The selected copy is bound to the attempt.
type ProviderRoute struct {
	ConnectionID         string `json:"connectionId"`
	ConnectionGeneration int64  `json:"connectionGeneration"`
	GrantID              string `json:"grantId"`
	GrantGeneration      int64  `json:"grantGeneration"`
	PolicyID             string `json:"policyId"`
	PolicyRevision       int64  `json:"policyRevision"`
	CredentialOwnerID    string `json:"credentialOwnerId"`
	CredentialGeneration int64  `json:"credentialGeneration"`
	PrincipalID          string `json:"principalId"`
	CredentialVersion    string `json:"credentialVersion"`
	Provider             string `json:"provider"`
	AuthKind             string `json:"authKind"`
	Executor             string `json:"executor"`
	Model                string `json:"model"`
	CapabilityRevision   int64  `json:"capabilityRevision"`
}

// ProviderAuthority is the immutable origin-resolved funding and route snapshot
// of one intent. Requester, product payer and credential owner remain separate.
// AllowedRoutes is filtered before balancing, then the selected route is checked
// again before disclosing the input and acknowledging dispatch. This historical
// snapshot alone never grants a new send after revocation. SpecDigest binds its
// fields and the input manifest; ContextManifestDigest is not a native handle.
type ProviderAuthority struct {
	// Runtime binds the actual executor/model/effort to this job. Version-zero
	// queue records predate personal-runtime authorization and cannot be sent.
	Runtime *ProviderRuntime `json:"runtime,omitempty"`
	// PersonalHostID is an explicitly selected owner machine, never inferred from inventory.
	PersonalHostID string `json:"personalHostId,omitempty"`
	// PersonalWorkerGeneration fences the proved machine credential independently of inventory.
	PersonalWorkerGeneration int64 `json:"personalWorkerGeneration,omitempty"`
	// WorkspaceMode is the work folder mode of a core_work run (none, read or write, D-113); empty for every other origin
	// and for a run of a work registered before the folder existed (IMPL-067 B4).
	WorkspaceMode string `json:"workspaceMode,omitempty"`
	// GrantedCapabilities are the capabilities a core_work run was granted (IMPL-067 B4 item 13). Intake accepts them only
	// as a subset of the personal worker's announced capabilities for its executor.
	GrantedCapabilities   []string        `json:"grantedCapabilities,omitempty"`
	Origin                string          `json:"origin"`
	ContainerID           string          `json:"containerId"`
	IntentID              string          `json:"intentId"`
	SubjectID             string          `json:"subjectId"`
	RequesterID           string          `json:"requesterId"`
	BudgetOwnerID         string          `json:"budgetOwnerId"`
	AgentID               string          `json:"agentId"`
	BehaviorVersion       int64           `json:"behaviorVersion"`
	FundingPlanID         string          `json:"fundingPlanId"`
	FundingRevision       int64           `json:"fundingRevision"`
	FundingEntryID        string          `json:"fundingEntryId,omitempty"`
	FundingEntryDigest    string          `json:"fundingEntryDigest,omitempty"`
	FundingPlanDigest     string          `json:"fundingPlanDigest,omitempty"`
	RootOperationID       string          `json:"rootOperationId"`
	WorkClass             string          `json:"workClass"`
	ContextRevisionID     string          `json:"contextRevisionId"`
	ContextManifestDigest string          `json:"contextManifestDigest"`
	VisibilityEpoch       int64           `json:"visibilityEpoch"`
	Bounds                ProviderBounds  `json:"bounds"`
	AllowedRoutes         []ProviderRoute `json:"allowedRoutes"`
}

// ProviderRuntime is the canonical CLI runtime resolved and authorized by Core.
type ProviderRuntime struct {
	PolicyVersion             int    `json:"policyVersion"`
	Executor                  string `json:"executor"`
	Model                     string `json:"model"`
	Effort                    string `json:"effort"`
	ResolutionReason          string `json:"resolutionReason,omitempty"`
	PersonalRuntimeAuthorized bool   `json:"personalRuntimeAuthorized,omitempty"`
}

const runtimeResolutionPlatformDefault = "platform_default"

// RequiresRuntimeAuthority reports whether an ordinary agent turn needs the
// versioned Core runtime claim. The two canonical Work service agents retain
// their separate Core-validated policy; other Work participants require the
// current agent runtime claim.
func (a ProviderAuthority) RequiresRuntimeAuthority() bool {
	return (a.Origin == "thread" && (a.WorkClass == "foreground" || a.WorkClass == "mutual" || a.WorkClass == "compaction")) ||
		(a.Origin == "messenger" && a.WorkClass == "task") ||
		(a.Origin == "work" && a.WorkClass == "owner_work" && !isCanonicalWorkServiceAgent(a.AgentID))
}

func isCanonicalWorkServiceAgent(agentID string) bool {
	// Core signs these exact pseudo-agent identities only after validating the
	// frozen service policy and digest. A prefix match would exempt arbitrary
	// Work participants from the ordinary agent runtime boundary.
	return agentID == "system:cooperator" || agentID == "system:ambient-work"
}

// Validate checks that a new authority carries explicit scope, generations and
// bounded input/output/time. An empty approved route set is a valid refusal;
// it never means that the scheduler may choose its own provider.
func (a ProviderAuthority) Validate() error {
	if err := a.checkWorkGrant(); err != nil {
		return err
	}
	if err := a.validateRuntime(); err != nil {
		return err
	}
	if (a.PersonalHostID == "") != (a.PersonalWorkerGeneration == 0) || a.PersonalWorkerGeneration < 0 || (a.PersonalHostID != "" && !ValidPersonalHostID(a.PersonalHostID)) {
		return ErrInvalid
	}
	if (a.FundingEntryID == "") != (a.FundingEntryDigest == "") || (a.FundingEntryID == "") != (a.FundingPlanDigest == "") {
		return ErrInvalid
	}
	if a.Origin == "" || a.ContainerID == "" || a.IntentID == "" || a.SubjectID == "" ||
		a.RequesterID == "" || a.BudgetOwnerID == "" || a.AgentID == "" || a.BehaviorVersion <= 0 ||
		a.FundingPlanID == "" || a.FundingRevision <= 0 || a.RootOperationID == "" || a.WorkClass == "" ||
		a.ContextRevisionID == "" || a.ContextManifestDigest == "" || a.VisibilityEpoch <= 0 || a.Bounds.Microcredits < 0 ||
		a.Bounds.InputTokens <= 0 || a.Bounds.OutputTokens <= 0 || a.Bounds.MaxInputBytes <= 0 || a.Bounds.DurationMS <= 0 || a.Bounds.DurationMS > int64((1<<63-1)/time.Millisecond) ||
		(a.Bounds.MoneyMicrounits != nil && *a.Bounds.MoneyMicrounits < 0) {
		return ErrInvalid
	}
	seen := map[ProviderRoute]bool{}
	for _, route := range a.AllowedRoutes {
		if !route.Valid() || seen[route] {
			return ErrInvalid
		}
		seen[route] = true
	}
	return nil
}

func (a ProviderAuthority) validateRuntime() error {
	if !a.RequiresRuntimeAuthority() {
		if a.Runtime != nil && a.Runtime.ResolutionReason != "" {
			return ErrInvalid
		}
		return nil
	}
	runtime := a.Runtime
	if runtime == nil || runtime.PolicyVersion != 1 || runtime.Executor == "" || runtime.Model == "" || runtime.Effort != strings.TrimSpace(runtime.Effort) {
		return ErrInvalid
	}
	if runtime.ResolutionReason != "" && runtime.ResolutionReason != runtimeResolutionPlatformDefault {
		return ErrInvalid
	}
	if runtime.ResolutionReason == runtimeResolutionPlatformDefault {
		if (a.Origin != OriginCoreTurn.Scope() && a.Origin != OriginMessengerTask.Scope()) || a.FundingPlanID != "platform" ||
			a.PersonalHostID != "" || runtime.PersonalRuntimeAuthorized || len(a.AllowedRoutes) == 0 {
			return ErrInvalid
		}
		for _, route := range a.AllowedRoutes {
			if wire.RouteKindOf(route.ConnectionID) != wire.RoutePlatform || route.Executor != runtime.Executor || route.Model != runtime.Model {
				return ErrInvalid
			}
		}
	}
	// Core owns catalogue resolution and entitlement. Its authenticated claim
	// records the effective tuple and whether this run needs the owner's PC;
	// downstream services validate that claim and its route without maintaining
	// a second model catalogue that could drift from Core.
	if runtime.PersonalRuntimeAuthorized {
		if a.PersonalHostID == "" || a.PersonalWorkerGeneration < 1 || len(a.AllowedRoutes) == 0 {
			return ErrInvalid
		}
		for _, route := range a.AllowedRoutes {
			if wire.RouteKindOf(route.ConnectionID) != wire.RoutePersonal || route.ConnectionID != wire.PersonalConnectionPrefix+a.PersonalHostID ||
				route.ConnectionGeneration != a.PersonalWorkerGeneration || route.CredentialOwnerID != a.BudgetOwnerID {
				return ErrInvalid
			}
		}
	}
	return nil
}

// Valid reports whether r explicitly identifies one approved route. A fake
// fixture may omit credential version and model; real routes cannot.
func (r ProviderRoute) Valid() bool {
	return r.ConnectionID != "" && r.ConnectionGeneration > 0 && r.GrantID != "" && r.GrantGeneration > 0 &&
		r.PolicyID != "" && r.PolicyRevision > 0 && r.CredentialOwnerID != "" && r.CredentialGeneration > 0 &&
		r.PrincipalID != "" && r.Provider != "" && r.AuthKind != "" && r.Executor != "" && r.CapabilityRevision > 0 &&
		(r.AuthKind == "fake" || (r.CredentialVersion != "" && r.Model != ""))
}
