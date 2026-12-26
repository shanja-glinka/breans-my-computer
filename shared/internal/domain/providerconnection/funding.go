package providerconnection

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// Funding work classes are separately configured; background work never inherits
// the foreground connection, payer or limits.
const (
	WorkForeground = "foreground"
	WorkMutual     = "mutual"
	WorkNaming     = "naming"
	WorkDigest     = "digest"
	WorkProfile    = "profile"
	WorkCompaction = "compaction"
	WorkTask       = "task"
	WorkChild      = "child"
	// WorkOwnerWork is the class of a Work run on the owner's own computer
	// (IMPL-067 B3). It is paired with [OriginWork] both ways.
	WorkOwnerWork = "owner_work"
	// WorkPoolSetup is the class of a turn of the pool-setup cooperator on a pool
	// draft (IMPL-067 slice 9). It is paired with [OriginPoolDraft] both ways.
	WorkPoolSetup = "pool_setup"
	// WorkWorkReview is the class of the run of the cooperator that reviews a work for its owner (IMPL-071, step 11). It is funded as
	// a turn of the pool-setup cooperator (the same origin [OriginPoolDraft], the person who asks pays, by their own resource
	// profile) but has its own class, its own scope version [WorkReviewScopeVersion] and, as the container of the ledger row and of
	// the choice of the resource, the id of the review, whose owner is read from work_reviews at every step of the admission.
	WorkWorkReview = "work_review"
)

// IsSetupWorkClass reports whether class is a work class the origin [OriginPoolDraft] carries: a turn of a setup cooperator or a
// review of a work.
func IsSetupWorkClass(class string) bool { return class == WorkPoolSetup || class == WorkWorkReview }

// OriginPoolDraft is the origin of a turn of the pool-setup cooperator (IMPL-067
// slice 9): the person who acts on a draft of a pool pays, by their own resource
// profile. It is a platform decision derived by the server, never a stored plan,
// and no grant or discovery names it, so [ValidOrigin] does not admit it.
const OriginPoolDraft = "pool_draft"

// PoolSetupAgentID is the pseudo-agent of the pool-setup cooperator: it has no row in the table of agents, like the
// ambient agents (ambient:naming), and so no agent session.
const PoolSetupAgentID = "system:cooperator"

// RoleAuthorAgentID is the pseudo-agent of the role author (IMPL-070 B4, D-128): a system agent of the same kind as the
// cooperator, that only talks. Its turns are funded as a turn of the pool-setup cooperator on the draft of a role: the same
// origin ([OriginPoolDraft]), work class ([WorkPoolSetup]) and scope ([ScopePoolDraft]), with the draft of the role as the
// container; only the agent id tells the two apart.
const RoleAuthorAgentID = "system:role-author"

// GuideAuthorAgentID identifies the system actor that proposes a teaching edit.
const GuideAuthorAgentID = "system:guide-author"

// GuideReaderAgentID identifies the system actor that simulates reading teaching text.
const GuideReaderAgentID = "system:guide-reader"

// IsSetupAgentID reports whether id is a pseudo-agent whose turn is funded as a pool-setup turn.
func IsSetupAgentID(id string) bool {
	return id == PoolSetupAgentID || id == RoleAuthorAgentID || id == GuideAuthorAgentID || id == GuideReaderAgentID
}

// ScopePoolDraft is the funding scope kind of a cooperator turn; it is paired with [OriginPoolDraft].
const ScopePoolDraft = "pool_draft"

// PoolDraftScopeVersion is the fixed scope version of a cooperator turn: its
// context is bound by the digest of its own input, not by a version of the draft (K62).
const PoolDraftScopeVersion int64 = 1

// WorkReviewScopeVersion is the fixed scope version of the run of a review of a work: the container it is bound to is a review,
// not a draft, and the check of its scope reads the owner of the review.
const WorkReviewScopeVersion int64 = 2

// OriginWork is the origin of a Work run (IMPL-067 B3): the owner's own core
// on the owner's own computer. The owner pays and no grant, plan entry or
// platform decision applies to it.
const OriginWork = "work"

// ScopeWork is the funding scope kind of a Work run; it is paired with [OriginWork].
const ScopeWork = "work"

// FundingPlan fixes one origin scope and category with either a legacy runtime
// or explicit per-agent/runtime entries. OwnerID
// is the product payer; a connection owner remains a different identity. A plan
// edits authority, never measured spending or the existing reservation ledgers.
type FundingPlan struct {
	ID, OwnerID, Origin, ContainerID, ScopeKind, WorkClass, Executor, Model string
	ConnectionIDs                                                           []string
	Bounds                                                                  Bounds
	// RootBounds explicitly caps a root family; nil preserves per-call funding.
	// Child work must bind the immutable snapshot of its originating parent.
	RootBounds *Bounds        `json:"rootBounds,omitempty"`
	Entries    []FundingEntry `json:"entries,omitempty"`
	Revision   int64
	Disabled   bool
	// Platform marks the server-derived decision used when the payer chose no
	// resource of their own for the container (IMPL-050). It is never stored
	// or accepted from a browser: it has no runtime or connection list, Select
	// admits the origin-pinned runtime, and routes come from registered workers.
	Platform bool `json:"platform,omitempty"`
}

// PlatformPlanID identifies the platform decision in authorities and snapshots.
// It is not a stored plan identity and never matches an explicit plan.
const PlatformPlanID = "platform"

// WorkPlanID names the owner's own computer decision of a Work run in run
// authorities. The decision is derived by the server and never stored (IMPL-067 B3).
const WorkPlanID = "work"

// ErrNoResource reports that the platform decision applies but no registered
// worker subscription is currently available to users. It is distinct from a
// product quota refusal and from a denied explicit route.
var ErrNoResource = errors.New("no platform resource available")

// Refusals of a requester's own resource. Each is distinct from a quota
// refusal and is never followed by a platform fallback.
var (
	// ErrOwnKeyMissing: the chosen own key of the run's provider is absent or unusable.
	ErrOwnKeyMissing = fmt.Errorf("%w: own provider key is not available", ErrDenied)
	// ErrOwnKeyLimit: the own key's cumulative token limit is exhausted.
	ErrOwnKeyLimit = fmt.Errorf("%w: own provider key limit is exhausted", ErrDenied)
	// ErrOwnComputerUnavailable: no chosen own computer is online for the run.
	ErrOwnComputerUnavailable = fmt.Errorf("%w: own computer is not available", ErrNoResource)
	// ErrOwnComputerOffline reports an eligible Messenger computer that is offline.
	ErrOwnComputerOffline = fmt.Errorf("%w: own computer is offline", ErrOwnComputerUnavailable)
	// ErrGroupOwnerOnly refuses a group member's turn on the owner's computer.
	ErrGroupOwnerOnly = fmt.Errorf("%w: the group computer only answers its owner", ErrNoResource)
	// ErrOwnComputerRejected: the computer is online but its CLI binding was
	// refused (no allowance group, a blocked or unsupported CLI version).
	ErrOwnComputerRejected = fmt.Errorf("%w: own computer binding is rejected", ErrNoResource)
	// ErrOwnComputerConsent: the own computer works, but its owner has not confirmed «use my sign-in» (D-165).
	ErrOwnComputerConsent = fmt.Errorf("%w: own computer sign-in is not confirmed", ErrNoResource)
)

// ErrInputTooLarge refuses an agent run whose frozen input (bytes, or the
// token estimate of that input) exceeds the technical input bound of the
// selected plan entry. It wraps [ErrDenied] so every existing denial path
// still fails closed, but it is not a quota refusal: the person can make the
// message or its attachments smaller (D-66, clarified 26 October 2026).
var ErrInputTooLarge = fmt.Errorf("%w: run input exceeds the plan's input bound", ErrDenied)

// HostInputByteLimit is the failure code a host sends without dispatch when
// the prepared turn (prompt plus attachments) exceeds the authority's input
// bound. The user sees it as [ReasonInputTooLarge].
const HostInputByteLimit = "input_byte_limit"

// Safe user-facing refusal reasons for thread admission, failed executions
// and blocked Messenger tasks.
const (
	ReasonResourceUnavailable = "resource_unavailable"
	ReasonOwnKeyMissing       = "own_key_missing"
	ReasonOwnKeyLimit         = "own_key_limit"
	// ReasonOwnComputerOffline identifies an eligible Messenger computer that is offline.
	ReasonOwnComputerOffline     = "own_computer_offline"
	ReasonOwnComputerUnavailable = "own_computer_unavailable"
	ReasonOwnComputerRejected    = "own_computer_rejected"
	// ReasonOwnComputerConsent: the owner has not confirmed «use my sign-in» for the computer (D-165).
	ReasonOwnComputerConsent = "own_computer_consent"
	// ReasonGroupOwnerOnly identifies a group turn that only the owner may ask for on the owner's computer.
	ReasonGroupOwnerOnly = "group_owner_only"
	// ReasonInputTooLarge: the message with its context and attachments is
	// larger than the agent's technical input bound; not a quota refusal.
	ReasonInputTooLarge = "input_too_large"
	// ReasonWorkerUnavailable: the session's pinned worker cannot run it now
	// and no other worker is taken (IMPL-059 B3, D-92 item 4).
	ReasonWorkerUnavailable = "worker_unavailable"
	// ReasonWorkerDisabled: the pinned worker is switched off by the platform. It
	// is the availability code [AvailabilityDisabled] itself: the refusal a user
	// sees and the answer Orchestrator gives name the same fact, so one constant
	// carries both (IMPL-059 B3). ReasonWorkerUnavailable has no availability twin:
	// it is the refusal of a turn whose worker is not usable right now.
	ReasonWorkerDisabled = AvailabilityDisabled
)

// RefusalReason returns the most specific resource refusal reason of err, or
// "" when err is not a resource refusal. An input over the plan's bound is
// reported as [ReasonInputTooLarge], never as a quota refusal.
func RefusalReason(err error) string {
	switch {
	case errors.Is(err, ErrInputTooLarge):
		return ReasonInputTooLarge
	case errors.Is(err, ErrOwnKeyMissing):
		return ReasonOwnKeyMissing
	case errors.Is(err, ErrOwnKeyLimit):
		return ReasonOwnKeyLimit
	case errors.Is(err, ErrGroupOwnerOnly):
		return ReasonGroupOwnerOnly
	case errors.Is(err, ErrOwnComputerOffline):
		return ReasonOwnComputerOffline
	case errors.Is(err, ErrOwnComputerUnavailable):
		return ReasonOwnComputerUnavailable
	case errors.Is(err, ErrOwnComputerRejected):
		return ReasonOwnComputerRejected
	case errors.Is(err, ErrOwnComputerConsent):
		return ReasonOwnComputerConsent
	case errors.Is(err, ErrNoResource):
		return ReasonResourceUnavailable
	}
	return ""
}

// PlatformAccess is the administrator's switch of one registered worker
// subscription (Orchestrator principal) for user routing. A principal without
// a record is available; Reason is the recorded basis of the decision.
type PlatformAccess struct {
	PrincipalID, Reason, ChangedBy string
	Available                      bool
	ChangedAt                      time.Time
	Revision                       int64
}

// PlatformPrincipal is the administrator's view of one worker subscription of
// the platform resource: its registration, freshness and user availability.
// It contains no credential or account data. Access is nil when never switched.
type PlatformPrincipal struct {
	PrincipalID, HostID, Provider, AuthMode, State, Freshness string
	Executors                                                 []string
	Online                                                    bool
	Access                                                    *PlatformAccess
}

// Validate requires explicit bounds and prohibits cross-category fallback.
func (p FundingPlan) Validate() error {
	return p.validate(false)
}

// ValidateCurrent restricts newly stored plans to currently selectable models.
func (p FundingPlan) ValidateCurrent() error {
	return p.validate(true)
}

func (p FundingPlan) validate(current bool) error {
	if p.Origin == OriginWork {
		return p.validateWork()
	}
	if p.Origin == OriginPoolDraft || p.ScopeKind == ScopePoolDraft || IsSetupWorkClass(p.WorkClass) {
		return p.validatePoolDraft()
	}
	if p.ID == "" || p.OwnerID == "" || p.ContainerID == "" || p.Revision < 1 ||
		!slices.Contains([]string{WorkForeground, WorkMutual, WorkNaming, WorkDigest, WorkProfile, WorkCompaction, WorkTask, WorkChild}, p.WorkClass) {
		return ErrInvalid
	}
	if p.Origin != "thread" && p.Origin != "messenger" && p.Origin != OriginTask {
		return ErrInvalid
	}
	if p.ScopeKind != "thread" && p.ScopeKind != "agent" && p.ScopeKind != "conversation" && p.ScopeKind != ScopeProject {
		return ErrInvalid
	}
	if (p.ScopeKind == "conversation") != (p.Origin == "messenger") || (p.ScopeKind == "agent") != (p.WorkClass == WorkProfile) || (p.ScopeKind == ScopeProject) != (p.Origin == OriginTask) {
		return ErrInvalid
	}
	if p.RootBounds != nil && (p.RootBounds.Validate() != nil || p.RootBounds.Microcredits <= 0) {
		return ErrInvalid
	}
	if p.Platform {
		return p.validatePlatform()
	}
	if p.Origin == OriginTask {
		if err := p.validateTask(); err != nil {
			return err
		}
	}
	return p.validateEntries(current)
}

// validateWork checks the owner's own computer decision of a Work run (IMPL-067
// B3): no stored identity, no runtime, connection, entry or root family, and no
// credit bound, so the run reserves and settles no credits (contract §1–2).
func (p FundingPlan) validateWork() error {
	if p.ID != "" || p.OwnerID == "" || p.ContainerID == "" || p.Revision != 1 || p.ScopeKind != ScopeWork || p.WorkClass != WorkOwnerWork ||
		p.Platform || p.Disabled || p.Executor != "" || p.Model != "" || len(p.ConnectionIDs) != 0 || len(p.Entries) != 0 || p.RootBounds != nil ||
		p.Bounds.Exact || p.Bounds.Microcredits != 0 {
		return ErrInvalid
	}
	return p.Bounds.Validate()
}

// validatePoolDraft checks the platform decision of a cooperator turn (IMPL-067
// slice 9): the three pool-draft markers come together, and the plan is the
// server-derived platform envelope with no runtime, connection, entry or root family.
func (p FundingPlan) validatePoolDraft() error {
	if p.ID != PlatformPlanID || p.OwnerID == "" || p.ContainerID == "" || p.Revision != 1 || !p.Platform || p.Disabled ||
		p.Origin != OriginPoolDraft || p.ScopeKind != ScopePoolDraft || !IsSetupWorkClass(p.WorkClass) ||
		p.Executor != "" || p.Model != "" || len(p.ConnectionIDs) != 0 || len(p.Entries) != 0 || p.RootBounds != nil || p.Bounds.Exact {
		return ErrInvalid
	}
	return p.Bounds.Validate()
}

// validatePlatform checks the runtime-agnostic platform envelope: thread,
// conversation or agent (persona profile) scope only, no explicit runtime,
// connections or entries.
func (p FundingPlan) validatePlatform() error {
	if p.ID != PlatformPlanID || (p.ScopeKind != "thread" && p.ScopeKind != "conversation" && p.ScopeKind != "agent") || p.Executor != "" || p.Model != "" ||
		len(p.ConnectionIDs) != 0 || len(p.Entries) != 0 || p.Bounds.Exact {
		return ErrInvalid
	}
	if p.RootBounds != nil && !FitsFamilyBounds(p.Bounds, *p.RootBounds) {
		return ErrInvalid
	}
	return p.Bounds.Validate()
}
