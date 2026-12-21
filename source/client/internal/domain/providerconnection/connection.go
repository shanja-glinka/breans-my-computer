package providerconnection

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
)

// Authorization errors never identify another owner's account or credential.
var (
	ErrNotFound         = errors.New("provider connection not found")
	ErrDenied           = errors.New("provider route denied")
	ErrAuthorityChanged = errors.New("provider authority changed")
	ErrInvalid          = errors.New("invalid provider authority")
	ErrConflict         = errors.New("provider authority version conflict")
	ErrUnavailable      = errors.New("provider authority unavailable")
)

// Connection states distinguish an unverified candidate from execution authority.
const (
	StateCandidate = "candidate"
	StateActive    = "active"
	StateRevoked   = "revoked"
)

// Bounds describes independently measured units of one immutable operation.
// MoneyMicrounits is nil when monetary coverage is unknown; credits are not money.
// The JSON names are a stored contract: ledger SQL reads them (own-key usage).
type Bounds struct {
	Microcredits    int64  `json:"Microcredits"`
	MoneyMicrounits *int64 `json:"MoneyMicrounits"`
	Currency        string `json:"Currency"`
	InputTokens     int64  `json:"InputTokens"`
	OutputTokens    int64  `json:"OutputTokens"`
	DurationMS      int64  `json:"DurationMS"`
	MaxInputBytes   int64  `json:"MaxInputBytes"`
	Exact           bool   `json:"Exact"`
}

// Validate rejects unknown monetary bounds in exact-budget mode.
func (b Bounds) Validate() error {
	if b.Microcredits < 0 || b.InputTokens <= 0 || b.OutputTokens <= 0 || b.DurationMS <= 0 || b.MaxInputBytes <= 0 ||
		(b.MoneyMicrounits != nil && (*b.MoneyMicrounits < 0 || b.Currency == "")) ||
		(b.MoneyMicrounits == nil && b.Currency != "") || (b.Exact && (b.MoneyMicrounits == nil || b.OutputTokens <= 0)) {
		return ErrInvalid
	}
	return nil
}

// MaxBounds is an explicitly configured policy or grant envelope. Credits,
// input/output tokens, bytes and time require positive limits; monetary limits
// remain independent and nil means monetary coverage was not configured.
type MaxBounds struct {
	Microcredits    *int64
	MoneyMicrounits *int64
	Currency        string
	InputTokens     *int64
	OutputTokens    *int64
	DurationMS      *int64
	MaxInputBytes   *int64
}

// Validate checks independently typed limits without converting between units.
func (m MaxBounds) Validate() error {
	for _, v := range []*int64{m.Microcredits, m.InputTokens, m.OutputTokens, m.DurationMS, m.MaxInputBytes} {
		if v == nil || *v <= 0 {
			return ErrInvalid
		}
	}
	if m.MoneyMicrounits != nil && *m.MoneyMicrounits < 0 {
		return ErrInvalid
	}
	if (m.MoneyMicrounits == nil) != (m.Currency == "") {
		return ErrInvalid
	}
	return nil
}

// Allows checks every configured dimension; unknown money is never treated as zero.
func (m MaxBounds) Allows(b Bounds) bool {
	if m.Validate() != nil || b.Validate() != nil {
		return false
	}
	for _, pair := range []struct {
		limit *int64
		value int64
	}{
		{m.Microcredits, b.Microcredits},
		{m.InputTokens, b.InputTokens},
		{m.OutputTokens, b.OutputTokens},
		{m.DurationMS, b.DurationMS},
		{m.MaxInputBytes, b.MaxInputBytes},
	} {
		if pair.limit != nil && pair.value > *pair.limit {
			return false
		}
	}
	return m.MoneyMicrounits == nil || (b.MoneyMicrounits != nil && b.Currency == m.Currency && *b.MoneyMicrounits <= *m.MoneyMicrounits)
}

// Policy records an explicit administrative approval for an exact auth topology.
// Approval is evidence supplied by the operator, not inferred from successful login.
type Policy struct {
	ID, Provider, AuthKind, DeploymentKind, Evidence, ApprovedBy string
	Revision                                                     int64
	Approved                                                     bool
	WorkClasses, Executors, Models                               []string
	Limits                                                       MaxBounds
	ValidUntil                                                   time.Time
}

// Validate checks that an approval names its evidence, expiry and exact capabilities.
func (p Policy) Validate() error {
	if p.ID == "" || p.Provider == "" || p.AuthKind == "" || p.DeploymentKind == "" || p.Evidence == "" ||
		p.Revision < 1 || p.ValidUntil.IsZero() || len(p.WorkClasses) == 0 || len(p.Executors) == 0 || len(p.Models) == 0 {
		return ErrInvalid
	}
	return p.Limits.Validate()
}

// Connection is the safe owner projection; it excludes secret references.
type Connection struct {
	ID, OwnerID, Provider, AuthKind, DeploymentKind, State, PolicyID string
	Generation, Version                                              int64
	CreatedAt                                                        time.Time
}

// Candidate is the browser-safe input for a new inactive connection.
type Candidate struct{ ID, OwnerID, Provider, AuthKind, DeploymentKind, ClientRequestID string }

// CredentialCandidate is trusted configuration returned by a credential authority.
// SecretReference is an opaque reference, never a plaintext key. It is not returned
// by catalogue, route, permit or GraphQL projections.
type CredentialCandidate struct {
	OwnerID, Provider, AuthKind, PrincipalID, CredentialVersion, AccountFingerprint, SecretReference string
	Executors, Models                                                                                []string
	CapabilityRevision                                                                               int64
	ExactMoneyCap                                                                                    bool
	// DrainConfirmed is trusted evidence that the previous generation has no active holder.
	DrainConfirmed bool
}

// Activation binds a validated configured credential to a policy using CAS.
type Activation struct {
	ConnectionID, OwnerID, PolicyID string
	ExpectedVersion, PolicyRevision int64
	Credential                      CredentialCandidate
}

// Grant authorizes a single subject in an exact origin/container scope.
type Grant struct {
	ID, ConnectionID, SubjectID, Origin, ContainerID string
	WorkClasses                                      []string
	Generation, Version                              int64
	Revoked                                          bool
	Limits                                           MaxBounds
}

// Validate rejects unscoped grants and malformed limits.
func (g Grant) Validate() error {
	if g.ID == "" || g.ConnectionID == "" || g.SubjectID == "" || !ValidOrigin(g.Origin) || g.ContainerID == "" || len(g.WorkClasses) == 0 {
		return ErrInvalid
	}
	return g.Limits.Validate()
}

// RouteRequest binds route authorization to the immutable origin intent and context.
// The origin resolves these identities; browser-supplied owner IDs are not proof.
type RouteRequest struct {
	SubjectID, RequesterID, BudgetOwnerID, Origin, ContainerID, WorkClass    string
	IntentID, AgentID, FundingPlanID, RootOperationID, ContextManifestDigest string
	ContextRevisionID                                                        string
	FundingEntryID                                                           string `json:",omitempty"`
	FundingEntryDigest                                                       string `json:",omitempty"`
	FundingPlanDigest                                                        string `json:",omitempty"`
	// PersonalHostID and PersonalWorkerGeneration bind an explicit personal-worker choice.
	// Their absence preserves shared-host routing; neither implies model authority.
	PersonalHostID           string `json:",omitempty"`
	PersonalWorkerGeneration int64  `json:",omitempty"`
	// WorkspaceMode and GrantedCapabilities are the Work grant of a role-based core_work run (D-113): the role's work
	// folder mode and the capabilities granted to it. Empty for every other run; they never imply model authority.
	WorkspaceMode       string   `json:",omitempty"`
	GrantedCapabilities []string `json:",omitempty"`
	// Runtime is the versioned, Core-resolved provider runtime of an ordinary
	// agent turn. A missing runtime is a legacy snapshot and cannot authorize a
	// new send; service Work runs keep their separate runtime policy.
	Runtime                                           *RuntimeAuthority `json:",omitempty"`
	BehaviorVersion, FundingRevision, VisibilityEpoch int64
	Executor, Model                                   string
	// Bounds keeps its stored JSON name; ledger SQL reads provider_authority->'Bounds'.
	Bounds Bounds `json:"Bounds"`
	// AllowedRoutes preserves the immutable origin snapshot when binding a permit.
	// It is empty during the initial catalogue resolution before selection.
	AllowedRoutes []Route
}

// RuntimeAuthority binds the actual executor/model/effort to a provider run.
// PersonalRuntimeAuthorized is set only after Core has checked the private
// agent owner, payer and selected personal host route under its barrier.
type RuntimeAuthority struct {
	PolicyVersion             int    `json:"PolicyVersion"`
	Executor                  string `json:"Executor"`
	Model                     string `json:"Model"`
	Effort                    string `json:"Effort"`
	ResolutionReason          string `json:"ResolutionReason,omitempty"`
	PersonalRuntimeAuthorized bool   `json:"PersonalRuntimeAuthorized,omitempty"`
}

// RuntimeResolutionPlatformDefault records that Core selected its current
// provider default because the pinned expanded runtime could not use a
// previously selected platform route.
const RuntimeResolutionPlatformDefault = "platform_default"

// ValidateRuntimeAuthority rejects absent or mismatched runtime claims. Legacy
// authorities deliberately fail closed instead of inferring runtime from a
// pinned profile or a host's local CLI defaults.
func (r RouteRequest) ValidateRuntimeAuthority() error {
	if r.Runtime == nil || r.Runtime.PolicyVersion != 1 || r.Runtime.Executor == "" || r.Runtime.Model == "" ||
		r.Runtime.Executor != r.Executor || r.Runtime.Model != r.Model || r.Runtime.Effort != strings.TrimSpace(r.Runtime.Effort) ||
		r.Runtime.PersonalRuntimeAuthorized && (r.PersonalHostID == "" || r.PersonalWorkerGeneration < 1) ||
		(r.Runtime.ResolutionReason != "" && r.Runtime.ResolutionReason != RuntimeResolutionPlatformDefault) {
		return ErrDenied
	}
	if r.Runtime.ResolutionReason == RuntimeResolutionPlatformDefault {
		if r.FundingPlanID != PlatformPlanID || r.PersonalHostID != "" || r.Runtime.PersonalRuntimeAuthorized || len(r.AllowedRoutes) == 0 {
			return ErrDenied
		}
		for _, route := range r.AllowedRoutes {
			if route.GrantID != PlatformPlanID || route.PolicyID != PlatformPlanID || route.CredentialOwnerID != PlatformPlanID ||
				route.Executor != r.Runtime.Executor || route.Model != r.Runtime.Model {
				return ErrDenied
			}
		}
	}
	return nil
}

// Validate checks required immutable authority and context bindings.
func (r RouteRequest) Validate() error {
	if (r.PersonalHostID == "") != (r.PersonalWorkerGeneration == 0) || r.PersonalWorkerGeneration < 0 {
		return ErrInvalid
	}
	if (r.FundingEntryID == "") != (r.FundingEntryDigest == "") || (r.FundingEntryID == "") != (r.FundingPlanDigest == "") {
		return ErrInvalid
	}
	if r.SubjectID == "" || r.RequesterID == "" || r.BudgetOwnerID == "" || !validRouteOrigin(r.Origin) || r.ContainerID == "" ||
		r.WorkClass == "" || r.IntentID == "" || r.AgentID == "" || r.BehaviorVersion < 1 || r.FundingPlanID == "" ||
		r.FundingRevision < 1 || r.RootOperationID == "" || r.ContextManifestDigest == "" || r.ContextRevisionID == "" || r.VisibilityEpoch < 1 || r.Executor == "" || r.Model == "" {
		return ErrInvalid
	}
	if (r.Origin == OriginWork) != (r.WorkClass == WorkOwnerWork) || (r.Origin == OriginPoolDraft) != IsSetupWorkClass(r.WorkClass) {
		return ErrInvalid
	}
	if r.Origin == OriginPoolDraft && (r.RequesterID != r.BudgetOwnerID || r.SubjectID != r.RequesterID) {
		// The person who acts pays: a cooperator turn is never another person's turn on a resource (K64).
		return ErrInvalid
	}
	return r.Bounds.Validate()
}

// ValidateSelection checks that the chosen route belongs to this immutable
// origin snapshot and uses its exact executor and model.
func (r RouteRequest) ValidateSelection(selected Route) error {
	if r.Validate() != nil || selected.Validate() != nil || r.Executor != selected.Executor || r.Model != selected.Model || !slices.Contains(r.AllowedRoutes, selected) {
		return ErrInvalid
	}
	return nil
}

// Route is a credential-free, generation-bound candidate for grant-first scheduling.
// Every route requires an explicit scoped grant, including owner use.
// The JSON names are a stored contract: ledger SQL reads ConnectionID and
// CredentialOwnerID of agent_quota_ledger.provider_route.
type Route struct {
	ConnectionID         string `json:"ConnectionID"`
	GrantID              string `json:"GrantID"`
	PrincipalID          string `json:"PrincipalID"`
	CredentialVersion    string `json:"CredentialVersion"`
	CredentialOwnerID    string `json:"CredentialOwnerID"`
	PolicyID             string `json:"PolicyID"`
	Provider             string `json:"Provider"`
	AuthKind             string `json:"AuthKind"`
	Executor             string `json:"Executor"`
	Model                string `json:"Model"`
	ConnectionGeneration int64  `json:"ConnectionGeneration"`
	CredentialGeneration int64  `json:"CredentialGeneration"`
	GrantGeneration      int64  `json:"GrantGeneration"`
	PolicyRevision       int64  `json:"PolicyRevision"`
	CapabilityRevision   int64  `json:"CapabilityRevision"`
}

// Validate checks the identities needed before dispatch.
func (r Route) Validate() error {
	if r.ConnectionID == "" || r.PrincipalID == "" || r.CredentialVersion == "" || r.CredentialOwnerID == "" || r.PolicyID == "" ||
		r.Provider == "" || r.AuthKind == "" || r.Executor == "" || r.Model == "" || r.ConnectionGeneration < 1 ||
		r.CredentialGeneration < 1 || r.PolicyRevision < 1 || r.CapabilityRevision < 1 || r.GrantID == "" || r.GrantGeneration < 1 {
		return ErrInvalid
	}
	return nil
}

// ValidOrigin distinguishes domain scopes from execution transport origins.
// It does not admit [OriginWork] or [OriginPoolDraft]: such a run has no grant,
// plan entry or discovery to validate, so the grant and discovery paths keep refusing them.
func ValidOrigin(origin string) bool {
	return origin == "thread" || origin == "messenger" || origin == "task"
}

// validRouteOrigin admits the origins a route request may carry: the domain
// scopes of [ValidOrigin], the owner's own Work computer ([OriginWork]) and the
// pool-setup cooperator ([OriginPoolDraft]).
func validRouteOrigin(origin string) bool {
	return ValidOrigin(origin) || origin == OriginWork || origin == OriginPoolDraft
}

// PageRequest selects an independent owner-scoped keyset page, bounded at 100.
// AfterID is the opaque connection or grant identity returned by the previous page.
type PageRequest struct {
	AfterID string
	First   int
}

// Validate checks page bounds without interpreting another family's cursor.
func (p PageRequest) Validate() error {
	if p.First < 1 || p.First > 100 {
		return ErrInvalid
	}
	return nil
}

// ConnectionPage is a complete bounded page of safe owner projections.
type ConnectionPage struct {
	Items       []Connection
	HasNextPage bool
	EndID       string
}

// GrantPage is an owner-only page of explicit subject/container authorizations.
type GrantPage struct {
	Items       []Grant
	HasNextPage bool
	EndID       string
}

// AllowsModel reports whether an approved model matches exactly or by same-executor succession.
func AllowsModel(approved []string, model string) bool {
	return slices.ContainsFunc(approved, func(id string) bool { return id == model || models.Inherits(id, model) })
}

// EligiblePolicy checks provider/auth/runtime/model/work class and expiry.
func EligiblePolicy(p Policy, c Connection, req RouteRequest, now time.Time) bool {
	return p.Approved && now.Before(p.ValidUntil) && p.Provider == c.Provider && p.AuthKind == c.AuthKind &&
		p.DeploymentKind == c.DeploymentKind && slices.Contains(p.WorkClasses, req.WorkClass) &&
		slices.Contains(p.Executors, req.Executor) && AllowsModel(p.Models, req.Model) && p.Limits.Allows(req.Bounds)
}
