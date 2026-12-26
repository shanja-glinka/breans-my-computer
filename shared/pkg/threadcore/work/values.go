package work

import (
	"reflect"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// Participant is one member of a work. ID identifies the member inside the work,
// and AgentID names the agent definition the member runs. Roles are the work roles
// the member holds and DefaultRole is the one an item gets when its assignment names
// none; a member of a work registered before roles existed has neither. One member
// keeps its identity when its items change role (AFD A06).
//
// Kind tells what the member is: a member of the team, or a service participant of the work (the cooperator or the
// ambient, D-117). An empty Kind is a member, so a work registered before service participants keeps its encoding.
// A service participant has no role, so it is told apart by its Kind and never by a reserved role key (K95).
// InboxCursor is the sequence up to which the peer messages and questions addressed to the member are provided to
// it: a record is provided when an attempt whose snapshot held it ended without a failure (K81, K105). It is a
// running position, not configuration, so it takes no part in the comparison of two configurations.
type Participant struct {
	ID          string
	AgentID     string
	Roles       []string `json:",omitempty"`
	DefaultRole string   `json:",omitempty"`
	// RoleGrants are the effective per-role capabilities Core supplied for this participant. An absent role entry is
	// unknown or partial metadata; an entry with no capabilities is a known empty grant.
	RoleGrants  []RoleGrant     `json:",omitempty"`
	Kind        ParticipantKind `json:",omitempty"`
	InboxCursor int64           `json:",omitempty"`
}

// RoleGrant is the effective workspace mode and capabilities Core supplied for one participant role.
type RoleGrant struct {
	Key          string
	Workspace    string
	Capabilities []string
}

const (
	// MaxRoleGrantCapabilities matches the maximum capability count in an assembly role grant.
	MaxRoleGrantCapabilities = 64
	// MaxRoleGrantCapabilityBytes matches the maximum capability name size in an assembly role grant.
	MaxRoleGrantCapabilityBytes = 128
)

// ParticipantKind tells what a participant is.
type ParticipantKind string

// Kinds of participants. The empty kind equals ParticipantMember.
const (
	// ParticipantMember is a member of the team of the work, an agent of the pool.
	ParticipantMember ParticipantKind = "member"

	// ParticipantCooperator is the cooperator of the work, a service participant with the id CooperatorID.
	ParticipantCooperator ParticipantKind = "cooperator"

	// ParticipantAmbient is the ambient of the work, a service participant with the id AmbientID that only observes.
	ParticipantAmbient ParticipantKind = "ambient"
)

// ServiceIDPrefix starts the id of every service participant. A command that comes in from outside never names an
// actor with it.
const ServiceIDPrefix = "svc:"

// Reserved identifiers of the service participants of a work (D-117). A member never has one of them.
const (
	// CooperatorID is the id of the cooperator of a work.
	CooperatorID = "svc:cooperator"

	// AmbientID is the id of the ambient of a work.
	AmbientID = "svc:ambient"
)

// Service reports whether the kind is a service participant.
func (k ParticipantKind) Service() bool {
	return k == ParticipantCooperator || k == ParticipantAmbient
}

// RoleSpec is the review and duty policy of one work role, carried in the configuration
// of the work: ReviewBy is the role key whose holders review the results of this role
// (empty when none), and Duty marks the role that receives duty events.
// RoleSpec is the review and duty policy of one role of a work. ReviewBy names the role that reviews the results of
// this role, and TakeoverBy names the role that takes a task of this role over once its review rounds are used up
// (IMPL-071, D-138). TakeoverBy is omitted while empty, so the encoding of every existing policy stays the same.
type RoleSpec struct {
	Key        string
	ReviewBy   string
	Duty       bool
	TakeoverBy string `json:",omitempty"`
	// DevelopmentStep is the frozen stage of this role in an authenticated development team.
	DevelopmentStep string `json:",omitempty"`
	// BatchCheck marks a role with a check of the batch among its tools (IMPL-072 A7): a batch with a part of the role is accepted only
	// once its checks passed on its current version or the owner refused them.
	BatchCheck bool `json:",omitempty"`
}

// Limits holds the bounds of a work. MaxParallelPerParticipant caps the attempts
// one participant runs at once, MaxAttempts caps the attempts one item may use, and
// MaxReviewRounds caps the fix rounds a review loop runs before it waits for the owner.
//
// InboxTurnsPerHour caps the attempts of inbox items one participant starts in the window InboxWindowMs, but for the turns that serve a
// follow-up of the owner (inboxTurns),
// ReconsiderMinMs and ReconsiderMaxMs bound how far ahead a wait may set its reconsideration, and ContinuesPerItem
// caps the continue actions one item takes (K103, K114). The limits of the service participants follow (K89, K120):
// ProviderDeferralMs is how long a work is held back after the provider refused for its limit,
// CooperatorTurnsPerHour and AmbientTurnsPerHour cap the turns of the two participants in the window InboxWindowMs,
// NoProgressTurns is how many turns of the cooperator in a row may change nothing, and AnswerWindowMs is how long an
// internal question may wait for its answer. Zero means the default of the domain (DefaultInboxTurnsPerHour,
// DefaultReconsiderMinMs, DefaultReconsiderMaxMs, DefaultContinuesPerItem, DefaultProviderDeferralMs,
// DefaultCooperatorTurnsPerHour, DefaultNoProgressTurns, DefaultAmbientTurnsPerHour, DefaultAnswerWindowMs). Stored zero
// values keep their encoding and use the current domain defaults; explicit positive values keep their policy limit.
// The host initially takes explicit values from Core's registration policy (register_assembly.go).
//
// ClaimWaitMs is how long a task posted to a role may wait in the queue of the role before the core tells the cooperator
// that nobody took it (IMPL-070, D-126, D-121); zero means DefaultClaimWaitMs.
type Limits struct {
	MaxParallelPerParticipant int
	MaxAttempts               int
	MaxReviewRounds           int   `json:",omitempty"`
	InboxTurnsPerHour         int   `json:",omitempty"`
	ReconsiderMinMs           int64 `json:",omitempty"`
	ReconsiderMaxMs           int64 `json:",omitempty"`
	ContinuesPerItem          int   `json:",omitempty"`
	ProviderDeferralMs        int64 `json:",omitempty"`
	CooperatorTurnsPerHour    int   `json:",omitempty"`
	NoProgressTurns           int   `json:",omitempty"`
	AmbientTurnsPerHour       int   `json:",omitempty"`
	AnswerWindowMs            int64 `json:",omitempty"`
	ClaimWaitMs               int64 `json:",omitempty"`
	// SessionBudgetTokens and SessionPressurePercent are the budget of the session of a task, in tokens, and the share of it, in percent, at which
	// the cooperator is told in advance (IMPL-072 A2, D-148 item 3): settings of the owner, within [MinSessionBudgetTokens, MaxSessionBudgetTokens]
	// and [MinSessionPressurePercent, MaxSessionPressurePercent]. Zero means the default (DefaultSessionBudgetTokens, DefaultSessionPressurePercent),
	// so a work registered before they existed keeps its encoding and runs as before.
	SessionBudgetTokens    int64 `json:",omitempty"`
	SessionPressurePercent int   `json:",omitempty"`
	// SessionParticipants are the settings of the session of a task the owner set for single participants of the work (IMPL-072, D-148 item 3,
	// the owner's requirement of 17 November: "the limits of the context are set by the settings of the work and of its participants"): for a
	// session of a participant named here its value comes before the work's. At most one entry per participant, ordered by its id
	// (CheckSessionParticipants); an entry of a participant the work no longer has is kept and ignored. Empty — none, so a work registered before
	// they existed keeps its encoding.
	SessionParticipants []SessionSetting `json:",omitempty"`
}

// SessionSetting is the budget of the session of a task and the share of it at which the cooperator is told, set for one participant of the
// work (IMPL-072, D-148): zero is not set, and the value of the work (or the default) applies.
type SessionSetting struct {
	ParticipantID   string `json:"participantId"`
	BudgetTokens    int64  `json:"budgetTokens,omitempty"`
	PressurePercent int    `json:"pressurePercent,omitempty"`
}

// Equal reports whether two sets of limits are the same: every scalar limit and the settings of the participants in order. Limits holds a list,
// so it is not comparable with ==.
func (l Limits) Equal(o Limits) bool {
	a, b := l.SessionParticipants, o.SessionParticipants
	l.SessionParticipants, o.SessionParticipants = nil, nil
	return reflect.DeepEqual(l, o) && slices.Equal(a, b)
}

// Defaults of the limits that are zero in Limits, and the window of the inbox limit.
const (
	// DefaultInboxTurnsPerHour is the attempts of inbox items one participant may start in InboxWindowMs.
	DefaultInboxTurnsPerHour = 6
	// DefaultReconsiderMinMs is the nearest reconsideration of a wait, 60 seconds.
	DefaultReconsiderMinMs int64 = 60_000
	// DefaultReconsiderMaxMs is the furthest reconsideration of a wait, 24 hours.
	DefaultReconsiderMaxMs int64 = 86_400_000
	// DefaultContinuesPerItem is the continue actions one item may take.
	DefaultContinuesPerItem = 20
	// DefaultProviderDeferralMs is how long a work is held back at the provider limit, 15 minutes.
	DefaultProviderDeferralMs int64 = 15 * 60_000
	// DefaultCooperatorTurnsPerHour is the turns of the cooperator in InboxWindowMs.
	DefaultCooperatorTurnsPerHour = 120
	// DefaultNoProgressTurns is the turns of the cooperator in a row that may change nothing.
	DefaultNoProgressTurns = 3
	// DefaultAmbientTurnsPerHour is the turns of the ambient in InboxWindowMs.
	DefaultAmbientTurnsPerHour = 4
	// DefaultAnswerWindowMs is how long an internal question may wait for its answer, 30 minutes.
	DefaultAnswerWindowMs int64 = 30 * 60_000
	// DefaultClaimWaitMs is how long a task posted to a role waits for a free holder of the role before the cooperator is
	// told that nobody took it, one minute (IMPL-070, D-126).
	DefaultClaimWaitMs int64 = 60_000
	// InboxWindowMs is the window of the inbox limit, one hour.
	InboxWindowMs int64 = 3_600_000
)

// inboxTurns returns the inbox attempts per window the limits allow.
func (l Limits) inboxTurns() int {
	if l.InboxTurnsPerHour > 0 {
		return l.InboxTurnsPerHour
	}
	return DefaultInboxTurnsPerHour
}

// reconsiderBounds returns the nearest and the furthest reconsideration the limits allow.
func (l Limits) reconsiderBounds() (minMs, maxMs int64) {
	minMs, maxMs = l.ReconsiderMinMs, l.ReconsiderMaxMs
	if minMs <= 0 {
		minMs = DefaultReconsiderMinMs
	}
	if maxMs <= 0 {
		maxMs = DefaultReconsiderMaxMs
	}
	return minMs, maxMs
}

// providerDeferral returns how long a work is held back at the provider limit.
func (l Limits) providerDeferral() int64 {
	if l.ProviderDeferralMs > 0 {
		return l.ProviderDeferralMs
	}
	return DefaultProviderDeferralMs
}

// serviceTurns returns the turns per window the limits allow the service participant of the kind: the cooperator's or
// the ambient's. A kind that is no service kind has none.
func (l Limits) serviceTurns(kind ParticipantKind) int {
	switch kind {
	case ParticipantCooperator:
		if l.CooperatorTurnsPerHour > 0 {
			return l.CooperatorTurnsPerHour
		}
		return DefaultCooperatorTurnsPerHour
	case ParticipantAmbient:
		if l.AmbientTurnsPerHour > 0 {
			return l.AmbientTurnsPerHour
		}
		return DefaultAmbientTurnsPerHour
	}
	return 0
}

// noProgress returns how many turns of the cooperator in a row may change nothing.
func (l Limits) noProgress() int {
	if l.NoProgressTurns > 0 {
		return l.NoProgressTurns
	}
	return DefaultNoProgressTurns
}

// answerWindow returns how long an internal question may wait for its answer.
func (l Limits) answerWindow() int64 {
	if l.AnswerWindowMs > 0 {
		return l.AnswerWindowMs
	}
	return DefaultAnswerWindowMs
}

// claimWait returns how long a task posted to a role may wait in its queue before the cooperator is told that nobody took
// it (IMPL-070, D-126).
func (l Limits) claimWait() int64 {
	if l.ClaimWaitMs > 0 {
		return l.ClaimWaitMs
	}
	return DefaultClaimWaitMs
}

// continues returns the continue actions per item the limits allow.
func (l Limits) continues() int {
	if l.ContinuesPerItem > 0 {
		return l.ContinuesPerItem
	}
	return DefaultContinuesPerItem
}

// TrialRefusal explains why a trial cannot perform an external action.
const TrialRefusal = "идёт проба команды: наружу ничего не отправляем"

// TeamTrial identifies a trial across restarts. AcceptedTree is fixed when [State.TrialDone] first holds.
type TeamTrial struct {
	TrialOf, TrialDraft, TrialSource string
	TrialAttempt                     int32
	AcceptedTree                     string
}

// Active reports whether the Work is restricted to its own trial copy.
func (t TeamTrial) Active() bool { return t != (TeamTrial{}) }

// Work is the configuration of one work. OwnerID may stop items and accept
// results, RepresentativeID receives the messages that name no participant, and
// ConfigRevision is the opaque revision of the assembly the work was registered with.
// Roles holds the review policy per role and may be empty.
type Work struct {
	ID               string
	OwnerID          string
	Participants     []Participant
	RepresentativeID string
	ConfigRevision   string
	Limits           Limits
	Roles            []RoleSpec `json:",omitempty"`
	// LocalOnly keeps the Work and its journal on this computer.
	LocalOnly bool `json:",omitempty"`
	// LocalCooperatorID names the ordinary member chosen by the local owner.
	LocalCooperatorID string `json:",omitempty"`
	// Coop reports that Core announced the cooperation protocol when this work registered (K117). It is what the local
	// core knows about its Core for this work, so it selects the schema kind of an attempt (SchemaKindFor) and gates every
	// new action and record. It is set by the host from the registration answer, not by the registration command, and a
	// new revision does not clear it.
	Coop bool `json:",omitempty"`
	// FilesOut reports that Core announced work_files_out_v1 when this work registered: it announces the files of the texts of agents from
	// the projection and takes their bytes. Without it a text that carries files is refused: a Core that predates the files would confirm
	// the push and never announce the file, and the announcement would not be repeated after the update (IMPL-071 P7).
	FilesOut bool `json:",omitempty"`
	// Resources reports that Core announced work_resources_v1 when this work registered: it knows the action schema coop2 (the action release_box
	// of the cooperator, IMPL-071, D-143). Without it the cooperator keeps schema coop1, so a Core that predates the resource is never sent an action
	// it cannot read.
	Resources bool `json:",omitempty"`
	// Decisions reports that Core announced work_decisions_v1 when this work registered: it reads the journal of decisions in the projection and
	// knows the action schema coop3 (the actions note_decision and revise_decisions of the cooperator, IMPL-071, D-147). Without it the
	// cooperator keeps coop2 or coop1, so a Core that predates the journal is never sent an action it cannot read.
	Decisions bool `json:",omitempty"`
	// Handoff reports that Core announced work_handoff_v1 when this work registered: it knows the action schemas v3 and coop4, whose turns leave
	// a handoff with continue, wait and submit (IMPL-072, D-148). Without it the participants keep the schemas of before, so a Core that predates
	// the handoff is never sent a property it cannot read, and a work registered before keeps the protocol it had.
	Handoff bool `json:",omitempty"`
	// Engineer enables the engineering contract negotiated when the Work registered.
	Engineer bool `json:",omitempty"`
	// TaskSession reports that Core announced work_task_session_v1 when this work registered: the turns of one participant on one task go on
	// in one native session on the computer (IMPL-072 A1, D-148). Without it every attempt starts from the whole Work data, as before.
	TaskSession bool `json:",omitempty"`
	// SessionPolicy is what the cooperator chose in advance for a session of a task of a member that reaches its budget (IMPL-072 A2 step 6, D-148
	// item 3), with the action session_policy: SessionOnLimitRenew opens a new session from the Work data and the handoff, SessionOnLimitPause and
	// the empty policy pause the task until the cooperator decides. It is set only by that action and never by a registration.
	SessionPolicy string `json:",omitempty"`
	// Exchange reports that Core announced work_exchange_v1 for this work: the audience of the work allows its cooperator to exchange with the other
	// works of the owner on the computer (IMPL-072 A8). The computer cannot see who reads a conversation, so only Core may say so; until the owner
	// decides which audiences may share (D-148 item 9), no Core announces it and no work exchanges.
	Exchange bool `json:",omitempty"`
	// SessionRevision is the revision of the configuration the sessions of tasks go on under (IMPL-072, D-148; review of 17 November): the
	// ConfigRevision of the newest change of anything but the memory of a task, empty while that is ConfigRevision itself. A new revision that
	// changes at most the memory of a task (Limits.SessionBudgetTokens, Limits.SessionPressurePercent, Limits.SessionParticipants) keeps it, so a
	// session goes on and the new values bound its next turn through the usual policy at the budget; any other change sets it anew. Set only by
	// Reconfigure and the host's policy change, never by a registration.
	SessionRevision string `json:",omitempty"`
}

// ItemState is the state of an item. The values are the semantic states of the
// contract and are not an enum shared with transports.
type ItemState string

// States of an item.
const (
	// ItemAccepted is the state of an accepted item that has no executor yet, as a delegated part has until it is assigned.
	ItemAccepted ItemState = "accepted"

	// ItemReady is the state of an item with an executor whose prerequisites are done.
	ItemReady ItemState = "ready"

	// ItemRunning is the state of an item with one attempt in progress.
	ItemRunning ItemState = "running"

	// ItemWaiting is the state of an item that waits for the reason in WaitReason.
	ItemWaiting ItemState = "waiting"

	// ItemSubmitted is the state of an item whose executor delivered a result the owner has not accepted.
	ItemSubmitted ItemState = "submitted"

	// ItemDone is the state of an item whose result the owner accepted.
	ItemDone ItemState = "done"

	// ItemStopping is the state of an item whose running attempt was asked to cancel and is not confirmed yet.
	ItemStopping ItemState = "stopping"

	// ItemStopped is the state of an item that was stopped and does not run again.
	ItemStopped ItemState = "stopped"

	// ItemFailed is the state of an item whose attempts failed and whose retries are used up.
	ItemFailed ItemState = "failed"
)

// WaitReason tells what a waiting item waits for. Every item in ItemWaiting has one.
type WaitReason string

// Reasons a waiting item waits.
const (
	// WaitDependency means the item waits until the items it depends on are done.
	WaitDependency WaitReason = "dependency"

	// WaitProjectPaths means another local Work holds overlapping paths in the same Git repository.
	WaitProjectPaths WaitReason = "project_paths"
	// WaitProjectExchange means an unstarted task waits for an explicit handoff from another Work.
	WaitProjectExchange WaitReason = "project_exchange"

	// WaitQuestion means the item waits for an answer to its question.
	WaitQuestion WaitReason = "question"

	// WaitInput means the item waits for input from a person.
	WaitInput WaitReason = "input"

	// WaitExecutor means the item waits for reconciliation of an attempt whose external effect is unknown.
	WaitExecutor WaitReason = "executor"

	// WaitReview means the item waits for the owner after its review loop ended without an approval; WaitDetail
	// says why (WaitDetailReviewExhausted).
	WaitReview WaitReason = "review"

	// WaitContextLimit means the session of the task reached its budget and the cooperator chose no policy that renews it (IMPL-072 A2 step 6,
	// D-148 item 3): the task does not start until the cooperator renews its session (renew_session) or chooses the policy renew.
	WaitContextLimit WaitReason = "context_limit"

	// WaitCondition means the item waits for a condition its executor named with the wait action; Condition says
	// which and ReconsiderAtMs when the work looks at it again (INV-11: a wait always has a reason and a time of
	// reconsideration).
	WaitCondition WaitReason = "condition"
)

// WaitDetailReviewExhausted is the WaitDetail of an item that waits with WaitReview because its review rounds are used up.
const WaitDetailReviewExhausted = "review_exhausted"

// ItemKind tells what an item is for. The empty kind is a task, so an item of a work registered before the kinds
// existed is unchanged.
type ItemKind string

// Kinds of items.
const (
	// ItemKindTask is an assignment that closes with an accepted result: the default.
	ItemKindTask ItemKind = "task"

	// ItemKindInbox is the one open item of a participant that handles the messages, questions and requests addressed
	// to it. It closes itself when it is submitted, or without a model when nothing is left to provide.
	ItemKindInbox ItemKind = "inbox"

	// ItemKindCoordination is the one open item of the cooperator that handles the events of the work. It closes itself.
	ItemKindCoordination ItemKind = "coordination"

	// ItemKindObservation is an item of the ambient that observes on the request of the cooperator. It closes itself.
	ItemKindObservation ItemKind = "observation"

	// ItemKindCoopReview is the review of the repeated failures of the cooperator by a member of the team that holds a
	// reviewing role (IMPL-067 F-024, W07, K05): the core opens it, its executor only submits one text, which goes to the
	// cooperator, and it closes itself.
	ItemKindCoopReview ItemKind = "coop_review"
)

// SelfClosing reports whether an item of the kind closes by itself when it is submitted, without the acceptance of a
// person (D-118 p. 3). A task never depends on such an item.
func (k ItemKind) SelfClosing() bool {
	return k == ItemKindInbox || k == ItemKindCoordination || k == ItemKindObservation || k == ItemKindCoopReview
}

// OwnerDecisionProgressIDPrefix reserves progress notes generated from a representative's return or replan.
const OwnerDecisionProgressIDPrefix = OwnerProgressIDPrefix + "decision-"

// Item is one assignment of a work. LeadID owns the result of the item and
// AssigneeID is its one current executor. AddressedTo is the participant the
// accepted message named, or the representative. ParentID and DependsOn link the
// item to delegated parts. AcceptedSeq orders ready items first in, first out,
// Generation counts the attempts started for the item and Attempts counts its
// failed attempts. A question, a delegation and a suspension continue an attempt and
// do not count; a failure that uses up MaxAttempts fails the item at once with its
// reason. Role is the work role the item runs in, fixed at its assignment. ReviewOf names
// the item a review item reviews, FixOf names the item a fix item revises (its ParentID is
// the original item), and WaitDetail details WaitReason, or says why the executor holds the open attempt of a running
// item (HoldAttempt).
//
// Kind is what the item is for (empty is a task). RequestMessageID names the request the item is the obligation for,
// when the participant accepted a request of a colleague (K81). Continues counts the continue actions the item took;
// they are not failed attempts and Attempts does not grow. Condition and ReconsiderAtMs hold the reason and the time
// of reconsideration of an item that waits with WaitCondition.
type Item struct {
	ID              string
	WorkID          string
	AuthorID        string
	LeadID          string
	AssigneeID      string
	AddressedTo     string
	ParentID        string
	DependsOn       []string
	Goal            string
	SourceMessageID string
	HandoverTo      string
	Return          *PartReturn `json:",omitempty"`
	State           ItemState
	WaitReason      WaitReason
	FailureReason   string
	Revision        int64
	AcceptedSeq     int64
	Generation      int64
	Attempts        int
	Role            string
	ReviewOf        string
	FixOf           string
	// MergeOf names the finished writing part whose isolated lane this task repairs.
	MergeOf string `json:",omitempty"`
	// Merge binds a merge task to the verifier, both commit ids, and the conflict paths.
	Merge            *ProjectMerge `json:",omitempty"`
	WaitDetail       string
	Kind             ItemKind `json:",omitempty"`
	RequestMessageID string   `json:",omitempty"`
	Continues        int      `json:",omitempty"`
	Condition        string   `json:",omitempty"`
	ReconsiderAtMs   int64    `json:",omitempty"`
	// ObservesItemID, ObserveSinceSeq and ObserveUpToSeq belong to an observation item: the item the cooperator asked the
	// ambient to look at, and the range of events the observation covers, after ObserveSinceSeq up to and including
	// ObserveUpToSeq (INV-12). They are empty for every other kind, so no other item changes its encoding.
	ObservesItemID  string `json:",omitempty"`
	ObserveSinceSeq int64  `json:",omitempty"`
	ObserveUpToSeq  int64  `json:",omitempty"`
	// QueueRole and QueuedAtMs belong to a task the cooperator posted to a role (IMPL-070, D-126): while QueueRole is set the
	// item is ItemAccepted with no executor and waits in the queue of that role until the core hands it to a free holder or the
	// cooperator names a participant (ops_queue.go). QueuedAtMs is the time the item began to wait for a holder, zero until a
	// command that carries a time sees it. Both are empty for every other item and are cleared when the item gets an
	// executor or is stopped, so no other item changes its encoding.
	QueueRole  string `json:",omitempty"`
	QueuedAtMs int64  `json:",omitempty"`
	// After are the sibling tasks this task follows (DelegatePart.After): while it waits in the queue of its role the core
	// hands it out only when each of them has passed, and its executor is shown their results. A participant the cooperator
	// names (Assign) starts it without them.
	After []string `json:",omitempty"`
	// Replaces names the stopped part whose place on the board this item takes.
	Replaces string `json:",omitempty"`
	// Takeover marks the fix item the core created to take a task over (IMPL-071, D-138): the fix goes to the role that
	// takes the task over once its review rounds are used up, instead of to the author of the rejected result. It is set
	// only on such a fix and omitted otherwise, so no other item changes its encoding.
	Takeover bool `json:",omitempty"`
	// ReviewHeld is the id of the review item a submitted result of a part of a batch with checks (or of a fix of such a part) will
	// get once the batch passes its checks on its version, or the owner refuses them (IMPL-072 A7.1): until then nobody reviews it.
	// It is empty for every other item and cleared when the review is opened, so no other item changes its encoding.
	ReviewHeld string `json:",omitempty"`
	// RenewSession marks a task whose next turn opens a new session of the task from the whole Work data and its handoff, because the cooperator
	// asked for it with renew_session (IMPL-072 A2 step 4, D-148). The start that opens the new session clears it, so no other item changes its
	// encoding.
	RenewSession bool `json:",omitempty"`
	// ReportOf marks a report item (IMPL-077 O2): the root task of the person whose answer the item follows, opened by the core
	// when the representative accepted a part after that answer (reportAfterAnswer). It is set only on such an item and omitted
	// otherwise, so no other item changes its encoding.
	ReportOf string `json:",omitempty"`
	// AnswerOf is, on a part the representative handed out of a root task of the person or of its serving item, the root task of
	// the person the part belongs to, fixed when the part is created (answerOfDelegation, IMPL-077 O2): a part accepted after the
	// answer of that root is reported to the person (reportAfterAnswer). It is empty on every other item and omitted then, so no
	// other item changes its encoding.
	AnswerOf string `json:",omitempty"`
	// RetriedGeneration is the Generation the task had when it was last started again after its attempts were used up (RetryItem, or Assign of the
	// cooperator, IMPL-119): the attempts up to it belong to an earlier series, which Attempts and the signal of repeated failures no longer
	// count. Zero for a task that was never started again.
	RetriedGeneration int64 `json:",omitempty"`
	// RetriedSeq is the sequence of the event of that last start (EventItemRetried): a signal about an earlier event speaks of an earlier series.
	RetriedSeq int64 `json:",omitempty"`
	// CooperatorRetried marks a task the cooperator started again once; it does not do so a second time, the owner may (IMPL-119).
	CooperatorRetried bool `json:",omitempty"`
}

// kind returns the kind of the item, a task when none is set.
func (it Item) kind() ItemKind {
	if it.Kind == "" {
		return ItemKindTask
	}
	return it.Kind
}

// AttemptOutcome tells how an attempt ended, or that it is still open.
type AttemptOutcome string

// Outcomes of an attempt.
const (
	// OutcomeOpen is the outcome of an attempt that has not ended.
	OutcomeOpen AttemptOutcome = ""

	// OutcomeSubmitted is the outcome of an attempt whose result made its item submitted.
	OutcomeSubmitted AttemptOutcome = "submitted"

	// OutcomeSuspended is the outcome of an attempt that ended because its item waits for an answer, a delegated part
	// or a condition (the wait action).
	OutcomeSuspended AttemptOutcome = "suspended"

	// OutcomeContinued is the outcome of an attempt that ended with the continue action: its item is ready for the
	// next attempt, no attempt failed and Attempts does not grow (K115).
	OutcomeContinued AttemptOutcome = "continued"

	// OutcomeFailed is the outcome of an attempt that failed in a known way, so a retry may follow.
	OutcomeFailed AttemptOutcome = "failed"

	// OutcomeUnknownEffect is the outcome of an attempt that may have had an external effect that is not confirmed; it is never retried by itself.
	OutcomeUnknownEffect AttemptOutcome = "unknown_effect"

	// OutcomeCancelled is the outcome of an attempt that was stopped before it finished.
	OutcomeCancelled AttemptOutcome = "cancelled"

	// OutcomeSuperseded is the outcome of an attempt the work moved past, kept as history.
	OutcomeSuperseded AttemptOutcome = "superseded"
)

// Snapshot is what the attempt sends to the executor, frozen with the attempt when it is
// scheduled (B4 N3): the configuration revision of the work, the role of the item, whether the
// run expects the structured action output, and the exact bytes of the data layer. Every resend
// of the execute request uses it as it is, so a later change of the work never changes the body.
// InboxUpTo is the sequence of the newest message or question addressed to the participant that the
// snapshot holds: it becomes the inbox cursor of the participant when the attempt ends without a failure (K81).
type Snapshot struct {
	// Development freezes whether Core should include the Development action
	// contract for this assignment. Core verifies the recipe and selects the role.
	Development bool `json:",omitempty"`
	// ProjectRead freezes the request for read-only access to the shared Work folder.
	ProjectRead    bool `json:",omitempty"`
	ConfigRevision string
	Role           string
	Schema         bool
	Context        string
	InboxUpTo      int64 `json:",omitempty"`
	// PressureFrom is set when every record of the inbox the layer shows for the first time is a signal of the pressure of a session
	// (SignalContextPressure): the sequence of the oldest of them, so the records shown are the ones from it to InboxUpTo. Zero when the layer shows
	// another record or none. The count of idle turns reads it (countTurn), because the inbox at the end of a turn is not the one it was given.
	PressureFrom int64 `json:",omitempty"`
	// ConditionsUpTo is the coverage of the layer of an item of one root: the sequence of the newest condition of that root
	// such that it and every older one stand in this layer in full, zero when none does. For a serving item (inbox,
	// coordination) it is where the next turn goes on. A result of the attempt that arrives
	// after a newer condition of the root was recorded is marked stale_conditions (W06).
	ConditionsUpTo int64 `json:",omitempty"`
	// SchemaKind is the version of the action schema the attempt was sent with, frozen with it (K83). Empty is the
	// schema of before cooperation (SchemaKindV1); see SchemaKindFor.
	SchemaKind string `json:",omitempty"`
	// EventsUpTo is, for an observation of the changes in a range of events, the sequence of the last event of the range that
	// the layer shows, every event of the range before it shown as well; zero when it shows none (IMPL-067 F-024). The events
	// up to it count as studied only when the attempt ended without a failure (eventsRead), as the inbox cursor moves.
	EventsUpTo int64 `json:",omitempty"`
	// SessionKey names the session of the task the attempt runs in (IMPL-072 A1); empty for an attempt of a work without sessions. ResumeAfter is
	// the execution request of the accepted turn the attempt may go on after, empty for the first turn of a session; SessionDelta is what a
	// resumed turn reads instead of the whole Context. All three are frozen with the attempt.
	SessionKey   string `json:",omitempty"`
	ResumeAfter  string `json:",omitempty"`
	SessionDelta string `json:",omitempty"`
	// SessionRenewed says why the attempt opened a new session where the session of its task could have gone on: SessionRenewedRequested when the
	// cooperator asked for it, SessionRenewedLimit when the session reached its budget; empty otherwise. Frozen with the attempt.
	SessionRenewed string `json:",omitempty"`
	// SessionRevision is Work.SessionRevision when the attempt started (IMPL-072, D-148): empty when the sessions went on under ConfigRevision
	// itself. The next attempt of the task goes on in the session only under the same revision of the sessions (State.sessionFor). Frozen with
	// the attempt.
	SessionRevision string `json:",omitempty"`
}

// Attempt is one start of an item. ExecutionRequestID is the identifier the caller
// gave the start, and ParticipantID is the executor the attempt ran for. Result is
// set when the attempt delivered a result, whether it was current or kept as history.
// RawOutput keeps the output of a run that failed as an invalid action. Snapshot is
// frozen at the start; StartedAtMs is the time of the command that started it, zero when that command carried no time.
type Attempt struct {
	ID                 string
	ItemID             string
	Generation         int64
	ExecutionRequestID string
	ParticipantID      string
	Outcome            AttemptOutcome
	Result             *Result
	RawOutput          string
	Snapshot           Snapshot
	StartedAtMs        int64 `json:",omitempty"`
	// IdleLimit marks a provider refusal before any work, which needs no continuation note.
	IdleLimit bool `json:",omitempty"`
	// ReconciledOutcome is the owner's finding held until the computer proves the old run ended.
	ReconciledOutcome AttemptOutcome `json:",omitempty"`
	// StaleConditions marks an attempt whose result was submitted after a condition of the root of its item was recorded
	// that the data layer of the attempt did not show. The result is kept and judged as any other; the mark is the fact
	// the cooperator learns from (W06, AFD 08:85).
	StaleConditions bool `json:",omitempty"`
	// FailureReason is the reason a current failure of the attempt reported, bounded as Item.FailureReason. The item keeps
	// only the newest reason, so the attempt keeps its own: two failures in a row with one reason are a signal (S1).
	FailureReason string `json:",omitempty"`
	// RefusalCode is the code of the refusal that made the action of the attempt an invalid output (FailAttemptInput
	// .RefusalCode): the reason stays ReasonInvalidActionOutput, so the signal of repeated failures (S1) and the turns the
	// model answered (seenLayers) read the attempt as before, and the code is what the next turn shows the model in the
	// section of its previous attempt. Empty for every other attempt.
	RefusalCode string `json:",omitempty"`
	// Handoff is what the participant left for the next turn when it ended this attempt (IMPL-072 A4): nil when it left none.
	Handoff *Handoff `json:",omitempty"`
	// Continuation is how the turn began as the computer reported it (ContinuationResumed or ContinuationReconstructed); empty while unknown.
	Continuation string `json:",omitempty"`
	// ContextTokens is the size of the context of the turn as the CLI measured it at its last call to the model, in tokens (IMPL-072 A2): zero
	// when the CLI reported no usage. It is the input of that call; the core adds the answer and what came after it (sessionUsage) and compares the
	// larger of the sum and its own estimate from bytes with the budget of the session.
	ContextTokens int64 `json:",omitempty"`
	// OutputTokens are the output tokens of the turn as the CLI reported them with ContextTokens (owner's finding P2 of 16 November): zero when it
	// reported none, and the core then estimates the answer from its bytes.
	OutputTokens int64 `json:",omitempty"`
}

// Result is the result an attempt delivered. Text and Evidence are kept as the
// executor sent them, and SubmittedBy is the participant that ran the attempt.
//
// ServiceAction is the word of the action of the representative whose one-line service result the text is, empty for every
// result in the words of a participant (IMPL-071 N31). It is a typed mark of where the text came from, written by the
// action that wrote the text and never read out of the text: a reader that must not show the line as an answer asks the mark,
// not the words.
type Result struct {
	ItemID        string
	AttemptID     string
	SubmittedBy   string
	Text          string
	Evidence      []string
	ServiceAction string
	// ToPerson marks an inbox result for publication to the conversation.
	ToPerson bool                  `json:",omitempty"`
	Delivery *ProjectDeliveryProof `json:",omitempty"`
}

// Question is a question an item asked during an attempt. AnswerMessageID is empty
// while the question is open and holds the message that answered it afterwards.
// AddressedTo is the participant the question is for. Empty or ToPerson marks a published question for the owner.
// A question routed to the representative for a decision has their id in AddressedTo and remains internal.
// ToPerson preserves the question's audience when the representative changes. Seq is the
// sequence of the event that recorded it. AskedAtMs is the time of the command that asked it, zero when that command
// carried no time; an internal question open longer than Limits.AnswerWindowMs is overdue (S4).
type Question struct {
	ID              string
	ItemID          string
	AskedBy         string
	Text            string
	AnswerMessageID string
	AddressedTo     string `json:",omitempty"`
	Seq             int64  `json:",omitempty"`
	ToPerson        bool   `json:",omitempty"`
	AskedAtMs       int64  `json:",omitempty"`
	// AnsweredSeq is the sequence of the question_answered event that linked the answer; zero while the question is open and for an
	// answer recorded before it was kept (version 41 of the store of the computer). An answer by a clarification links a message kept
	// earlier, so its order among the answers is this one, not the sequence of the message (IMPL-072 A5 step 1).
	AnsweredSeq int64 `json:",omitempty"`
	// Options are the answers the asker offers the person to choose from (IMPL-070): a reader shows them as buttons, and
	// the choice is answered as the text of the option's Value. They bind the answer only when Choice is set; otherwise any text answers the question.
	Options []QuestionOption `json:",omitempty"`
	// Sheet is the window the asker opens for the person (D-183, spec 09 `4): the checked specification as JSON, written by the
	// asker's runtime in its canonical form. The window is what Options are, a richer way to answer: it is kept with the question,
	// written once, belongs to a question for the person only and never binds the answer — any text answers the question. Empty for a
	// question without one.
	Sheet string `json:",omitempty"`
	// Choice is set on a question that the person answers with one of its Options only: the answer must be the Value of one of them,
	// and any other text is refused. It is set on the owner's question about an unknown Telegram write and on no other question.
	Choice bool `json:",omitempty"`
	// ServiceAction is the word of the line of the representative the text of this question is, with ServiceParams its values: the
	// owner's question about an unknown write is one such line. A client shows its own words for the word and the values and keeps
	// Text as the fallback. Both are written once with the question, and empty for every question in the words of a participant.
	ServiceAction string         `json:",omitempty"`
	ServiceParams []ServiceParam `json:",omitempty"`
}

// ServiceParam is one named value of a service line: Key is a short lower-case word (peer, message_id, code) and Value the text that
// fills it in the line a client shows, kept as it is. A value is data of the line, never an instruction.
type ServiceParam struct {
	Key   string
	Value string
}

// Bounds of the service code of a text of the representative (ServiceAction and ServiceParams).
const (
	// MaxServiceActionBytes bounds the word of a service action.
	MaxServiceActionBytes = 32
	// MaxServiceParams bounds the values one service line carries.
	MaxServiceParams = 4
	// MaxServiceParamKeyBytes bounds the key of a service value.
	MaxServiceParamKeyBytes = 16
	// MaxServiceParamValueBytes bounds a service value.
	MaxServiceParamValueBytes = 256
)

// QuestionOption is one offered answer of a question: Label is the short text of the button, Value the full text that
// answers the question when the person chooses it.
type QuestionOption struct {
	Label string
	Value string
}

// Bounds of the offered answers of a question.
const (
	// MaxQuestionOptions bounds the answers one question offers.
	MaxQuestionOptions = 8
	// MaxOptionLabelRunes bounds the label of an offered answer.
	MaxOptionLabelRunes = 48
	// MaxOptionValueBytes bounds the text of an offered answer.
	MaxOptionValueBytes = 1200
	// MaxSheetBytes bounds the specification of the window of a question as the core stores and sends it on (D-183, spec 09 §4.2): its
	// canonical form, which the runtime of the asker wrote after it checked the source the agent sent against its own 16 KiB bound
	// (domain/agentsheet.MaxSpecBytes). It is the bound of the canonical form (agentsheet.MaxCanonicalBytes), above that of the source,
	// because the canonical form writes the flags a source leaves out; the source limit is applied once, at the source.
	MaxSheetBytes = 20 << 10
)

// PeerMessageKind tells what a message between participants is.
type PeerMessageKind string

// Kinds of peer messages.
const (
	// PeerNote is information the recipient reads at its next attempt; it opens no item. It ends a wait in two cases only: the
	// wait on a condition of an inbox or coordination item the recipient already has open (the next tick, State.servingWakeDue), and the
	// stalled wait of a task the cooperator names by the reply to the stalled signal (wakeStalledWait).
	PeerNote PeerMessageKind = "note"

	// PeerRequest asks the recipient to take a part of the work. Delivery creates no obligation; only the recipient's
	// accept_request does (K81).
	PeerRequest PeerMessageKind = "request"

	// PeerAnswer answers an internal question; QuestionID names it.
	PeerAnswer PeerMessageKind = "answer"

	// PeerCondition names the kind "condition" of the wire. A condition is not a message between participants: it is
	// recorded as a Condition by RecordCondition, so a message of a turn with this kind is refused by SendMessages.
	PeerCondition PeerMessageKind = "condition"
)

// PeerMessage is one message between participants of a work, kept with its author, its recipient (a participant id of this
// work), the item it was sent from and the message it replies to. QuestionID names the question an answer
// answers. Seq is the sequence of the event that recorded it and orders it against the inbox cursor of the recipient.
type PeerMessage struct {
	ID         string
	From       string
	To         string
	Kind       PeerMessageKind
	Text       string
	ItemID     string
	ReplyTo    string `json:",omitempty"`
	QuestionID string `json:",omitempty"`
	Seq        int64
	// ForAnswer is, on a request to the representative, the root task of the person the request is about, taken from the chain of
	// the item it was sent from when it was sent (requestAnswerOf, IMPL-077 O2): a check the representative hands out for it keeps
	// that root (inboxAnswer). It is empty on every other message and when the chain names none, and omitted then.
	ForAnswer string `json:",omitempty"`
	// ServiceAction and ServiceParams are the service code of a line of the representative for the owner (Question.ServiceAction): the
	// receipt of a Telegram write is one. Empty for every message in the words of a participant.
	ServiceAction string         `json:",omitempty"`
	ServiceParams []ServiceParam `json:",omitempty"`
}

// Message is one accepted human message of a work, kept with its author, its
// addressing and its source text apart from any decision a model takes on it
// (§3 item 1). AddressedTo is the participant the acceptance resolved, or the unknown
// name the caller gave, and ReplyToQuestionID is the question the caller named for the
// reply; a clarification never rewrites either field. ItemID is the item the message
// created or continued; it is empty and NeedsClarification is true while its reply link
// or its addressee is ambiguous: the message is kept and waits for a clarification
// instead of creating a task by guess. Seq is the sequence of the event that first
// recorded the message, message_accepted or message_needs_clarification.
type Message struct {
	ID                 string
	AuthorID           string
	Text               string
	AddressedTo        string
	ReplyToQuestionID  string
	ItemID             string
	Seq                int64
	NeedsClarification bool
	// SourceSheetID is the owner form that produced this answer, when verified by Core.
	SourceSheetID string `json:",omitempty"`
	// Reply is the context of the message this one replied to, as it was frozen when the message was accepted (IMPL-071 P8).
	Reply *ReplyContext `json:",omitempty"`
}

// Condition is a standing condition of the work: a message of a person, kept by its id, with the interpretation of the
// participant that recorded it (W06, AFD 08:83). It is bound to one root assignment, the one RootItemID names, and
// applies to that item and to everything below it. The original text of the message stays the source: the
// interpretation is shown apart from it and never replaces it. AuthorID is who recorded the condition, the owner or the
// representative; the person who wrote the message is the author of the message. Seq is the sequence of the event that
// recorded it and orders it against the conditions the data layer of an attempt showed. ExecutionRequestID is the attempt
// whose turn recorded it, empty for the owner's: the result of that very attempt knows the condition it recorded.
type Condition struct {
	ID                 string
	RootItemID         string
	MessageID          string
	Interpretation     string
	AuthorID           string
	Seq                int64
	ExecutionRequestID string `json:",omitempty"`
}

// WorkHold holds back the whole work: while it stands no attempt is scheduled (K125). Reason is a word of the platform,
// WorkHoldLimits for the provider limit the queue reported; UntilMs is when the work is looked at again, and Tick lifts the
// hold at that time. Seq is the sequence of the event that started the hold. It is apart from HoldAttempt, which holds
// one open attempt.
type WorkHold struct { //nolint:revive // The design names it WorkHold, apart from HoldAttempt (K125).
	Reason  string
	UntilMs int64
	Seq     int64
}

// WorkHoldLimits is the reason of a WorkHold for the limit of the provider of the computer of the owner, and the
// WaitDetail of an attempt that limit holds (limits_exhausted:<t> of the queue, without the time).
const WorkHoldLimits = "limits_exhausted"

// CoopProgress tracks whether the turns of the cooperator on its coordination item move the work on (K123). Idle counts
// the coordination turns in a row that changed nothing but the coordination item itself; at Limits.NoProgressTurns the
// start of the coordination item is Paused. Kinds are the kinds of the signals delivered to the cooperator since its
// last turn with progress, sorted; while paused, a signal of another kind or a message of a person to the cooperator
// lifts the pause. LastAttempt is the coordination attempt counted last, so counting the same transition twice
// changes nothing. MovedSeq is the sequence of the newest event by which a turn of the cooperator moved the work on
// (movesTheWork, IMPL-067 F-005); zero until one did, so the encoding of a work before it does not change. A request for an
// observation of an item asked about after it, while the turns stand idle, is not asked again (Observe).
type CoopProgress struct {
	Idle        int          `json:",omitempty"`
	Paused      bool         `json:",omitempty"`
	Kinds       []SignalKind `json:",omitempty"`
	LastAttempt string       `json:",omitempty"`
	MovedSeq    int64        `json:",omitempty"`
	// ReviewItem, ReviewPrep and Escalated are the review of the repeated failures of the cooperator in the current episode,
	// which ends when a turn of the cooperator moves the work on (IMPL-067 F-024, W07, K05): the review item a member with a
	// reviewing role runs, the observation the ambient prepares for it, and whether the episode went to the person instead
	// (no reviewer, the review failed, or a failure came again after it). One review per episode, then the person: no chain.
	// The host keeps them, as MovedSeq; they are empty in a work before them.
	ReviewItem string `json:",omitempty"`
	ReviewPrep string `json:",omitempty"`
	Escalated  bool   `json:",omitempty"`
	// OwnerPaused marks the pause the owner commanded (PauseCooperator): it sets Paused as well, and while it stands no
	// signal, message of a person or review lifts Paused; only ResumeCooperator ends it. It is absent in a work before it.
	OwnerPaused bool `json:",omitempty"`
}

// State is the snapshot of one work that the transitions read and return. NextSeq is
// the sequence number the next journal event receives. Signals are the signals of the work (K88), Hold the hold of the
// whole work when one stands, and Progress the progress of the cooperator; all three are empty in a work without
// cooperation, so its encoding does not change.
type State struct {
	// Trial binds this Work to one team trial and its independent acceptance evidence.
	Trial TeamTrial `json:",omitzero"`
	// Project holds the local D-212 ledger only after an explicit owner request.
	Project   *Project `json:",omitempty"`
	Work      Work
	Items     []Item
	Attempts  []Attempt
	Questions []Question
	Messages  []Message
	// Files are the files the messages of persons carry, with their state on this computer (IMPL-071 P7); they are kept apart from the
	// messages, so a message keeps the comparable form it always had.
	Files []MessageFile `json:",omitempty"`
	// OutFiles are the files the agents attached to their results and questions, with the state of their transfer to Core (IMPL-071 P7,
	// stage 5); the bytes are in the file store of the computer.
	OutFiles     []OutFile     `json:",omitempty"`
	PeerMessages []PeerMessage `json:",omitempty"`
	Conditions   []Condition   `json:",omitempty"`
	Signals      []Signal      `json:",omitempty"`
	Hold         *WorkHold     `json:",omitempty"`
	Progress     *CoopProgress `json:",omitempty"`
	// Status is the last description of the work the cooperator published (K92); nil until it publishes one, so a work
	// without a status, and a work without a cooperator, encodes as before.
	Status *WorkStatus `json:",omitempty"`
	// Continuation is the note of an earlier work this one continues, attached once at its creation (IMPL-071 Z7); nil for a work that
	// continues nothing, so such a work encodes as before.
	Continuation *Continuation `json:",omitempty"`
	// Resource is the copy of the project of the work (IMPL-071, D-143); nil for a work without a box.
	Resource *Resource `json:",omitempty"`
	// Decisions is the journal of the decisions of the work with the entries that were removed (IMPL-071, D-147); empty for a work that
	// kept none, so such a work encodes as before.
	Decisions []Decision `json:",omitempty"`
	// BatchMarks are the last words of the computer on the checks of the batches of the work (IMPL-072 A7); empty for a work that has
	// none, so such a work encodes as before.
	BatchMarks []BatchMark `json:",omitempty"`
	// Exchanges are the exchanges this work sent to and received from other works (IMPL-072 A8); empty for a work that had none.
	Exchanges []Exchange `json:",omitempty"`
	// StoppedSeq is the sequence of the event that stopped the whole work at the word of its owner (StopWork: the owner deleted the
	// conversation of the work); zero for a work that runs, so such a work encodes as before.
	StoppedSeq int64 `json:",omitempty"`
	NextSeq    int64
}

// EventKind names what a journal event records.
type EventKind string

// Kinds of journal events.
const (
	// EventWorkRegistered records the registration of a work.
	EventWorkRegistered EventKind = "work_registered"

	// EventMessageAccepted records the acceptance of a human message.
	EventMessageAccepted EventKind = "message_accepted"

	// EventWorkStopped records that the owner stopped the whole work (StopWork): every open item stops and nothing starts again.
	EventWorkStopped EventKind = "work_stopped"

	// EventItemAccepted records the acceptance of a delegated item.
	EventItemAccepted EventKind = "item_accepted"

	// EventItemAssigned records the naming of the current executor of an item.
	EventItemAssigned EventKind = "item_assigned"

	// EventItemQueued records a delegated part posted to the queue of a role instead of a named participant (IMPL-070,
	// D-126); it follows the item_accepted event of the part, and the later item_assigned event is the hand-out.
	EventItemQueued EventKind = "item_queued"

	// EventItemRetasked records that the goal of a task that had not started was rewritten by the cooperator or the owner
	// (IMPL-070, D-126: the cooperator edits the tasks of the board).
	EventItemRetasked EventKind = "item_retasked"

	// EventItemRetried records that a failed task was started again with a new series of attempts by the owner (RetryItem) or by the
	// cooperator (Assign), IMPL-119.
	EventItemRetried EventKind = "item_retried"

	// EventItemStarted records the start of an attempt.
	EventItemStarted EventKind = "item_started"

	// EventResultSubmitted records a current result that made its item submitted.
	EventResultSubmitted EventKind = "result_submitted"

	// EventResultSuperseded records a result kept as history without a change to its item.
	EventResultSuperseded EventKind = "result_superseded"

	// EventAttemptFailed records a known failure that returned its item to ready.
	EventAttemptFailed EventKind = "attempt_failed"

	// EventAttemptUnknownEffect records an attempt whose external effect is unknown, which made its item wait for the executor.
	EventAttemptUnknownEffect EventKind = "attempt_unknown_effect"

	// EventAttemptSuperseded records an attempt report the work no longer accepts.
	EventAttemptSuperseded EventKind = "attempt_superseded"

	// EventItemFailed records an item whose retries are used up.
	EventItemFailed EventKind = "item_failed"

	// EventQuestionAsked records a question asked during an attempt.
	EventQuestionAsked EventKind = "question_asked"

	// EventQuestionAnswered records the answer that linked to a question.
	EventQuestionAnswered EventKind = "question_answered"
	// EventQuestionDismissed records a question the asker took down without an answer.
	EventQuestionDismissed EventKind = "question_dismissed"

	// EventItemDelegated records a part handed to another participant.
	EventItemDelegated EventKind = "item_delegated"

	// EventDependencyReleased records an item that became ready when its dependencies were done.
	EventDependencyReleased EventKind = "dependency_released"

	// EventHandoverProposed records a proposal to change the lead of an item.
	EventHandoverProposed EventKind = "handover_proposed"

	// EventHandoverAccepted records the acceptance of a proposed lead.
	EventHandoverAccepted EventKind = "handover_accepted"

	// EventResultAccepted records the owner's acceptance of a submitted result.
	EventResultAccepted EventKind = "result_accepted"

	// EventItemStopping records a stop that waits for the confirmation of a cancel.
	EventItemStopping EventKind = "item_stopping"

	// EventItemStopped records an item that is stopped.
	EventItemStopped EventKind = "item_stopped"

	// EventAttemptReconciled records the owner's finding about an attempt whose external effect was unknown.
	EventAttemptReconciled EventKind = "attempt_reconciled"

	// EventMessageNeedsClarification records a message kept without an item because its reply link or its addressee was ambiguous.
	EventMessageNeedsClarification EventKind = "message_needs_clarification"

	// EventMessageClarified records the owner's clarification that gives a kept message its item.
	EventMessageClarified EventKind = "message_clarified"

	// EventPartStopped records that a delegated part of the item was stopped and left its dependencies.
	EventPartStopped EventKind = "part_stopped"

	// EventReviewRequested records the review item created for a submitted result.
	EventReviewRequested EventKind = "review_requested"

	// EventReviewVerdict records the verdict a review item delivered.
	EventReviewVerdict EventKind = "review_verdict"

	// EventReviewApproved records an approval of a submitted result, which is ready for the owner.
	EventReviewApproved EventKind = "review_approved"

	// EventFixRequested records the fix item created for a review that requested changes.
	EventFixRequested EventKind = "fix_requested"

	// EventWorkReconfigured records the replacement of the configuration of the work by a new revision.
	EventWorkReconfigured EventKind = "work_reconfigured"

	// EventAttemptHeld records the reason the executor holds an open attempt without starting it.
	EventAttemptHeld EventKind = "attempt_held"

	// EventAttemptReleased records that the hold of an attempt ended while the attempt stayed open.
	EventAttemptReleased EventKind = "attempt_released"

	// EventFixApproved records an original item that became submitted, ready for the owner, because the review
	// approved its fix.
	EventFixApproved EventKind = "fix_approved"

	// EventReviewExhausted records an item whose review rounds are used up.
	EventReviewExhausted EventKind = "review_exhausted"

	// EventReviewSuperseded records a verdict that changed nothing because the owner decided the reviewed item first.
	EventReviewSuperseded EventKind = "review_superseded"

	// EventPeerMessageSent records a message between participants.
	EventPeerMessageSent EventKind = "peer_message_sent"

	// EventInboxOpened records the inbox item created for a participant that received a request or a question.
	EventInboxOpened EventKind = "inbox_opened"

	// EventRequestAccepted records the obligation a participant took by accepting a request.
	EventRequestAccepted EventKind = "request_accepted"

	// EventItemContinued records an attempt that ended with the continue action, so its item is ready again.
	EventItemContinued EventKind = "item_continued"

	// EventItemWaiting records an item that waits for a condition, with its reconsideration time.
	EventItemWaiting EventKind = "item_waiting"

	// EventWaitReconsidered records a wait reopened for reconsideration by time or an owner message, without declaring its condition satisfied.
	EventWaitReconsidered EventKind = "wait_reconsidered"

	// EventItemSelfClosed records an item of a self-closing kind, or a report item (Item.ReportOf), that closed without the
	// acceptance of a person.
	EventItemSelfClosed EventKind = "item_self_closed"

	// EventItemRequeued records a self-closing item that stays ready because records arrived after its snapshot.
	EventItemRequeued EventKind = "item_requeued"

	// EventPartAccepted records the acceptance of an internal part by the participant that handed it out.
	EventPartAccepted EventKind = "part_accepted"

	// EventConditionRecorded records a standing condition of a root assignment (W06).
	EventConditionRecorded EventKind = "condition_recorded"

	// EventResultStaleConditions records a result that was submitted after a condition of its root that its attempt did not
	// see (W06): the result stands, and the work keeps the fact.
	EventResultStaleConditions EventKind = "result_stale_conditions"

	// EventSignalRaised records a signal of the work (K88), derived by the core without a model.
	EventSignalRaised EventKind = "signal_raised"

	// EventWaitSatisfied records a wait whose condition came true, such as an obligation that is done, so its item is
	// ready again before its time of reconsideration.
	EventWaitSatisfied EventKind = "wait_satisfied"

	// EventWorkHeld records the hold of the whole work, or a later time of an existing hold (K125).
	EventWorkHeld EventKind = "work_held"

	// EventWorkReleased records the end of the hold of the whole work.
	EventWorkReleased EventKind = "work_released"

	// EventCooperatorPaused records the pause of the cooperator of the work by its owner (PauseCooperator): the team goes on.
	EventCooperatorPaused EventKind = "cooperator_paused"

	// EventCooperatorResumed records the owner's decision to run the cooperator again (ResumeCooperator), which lifts the
	// pause of the owner and any pause or escalation the core set itself.
	EventCooperatorResumed EventKind = "cooperator_resumed"

	// EventObservationRequested records the observation item the cooperator created for the ambient, with the range of
	// events it covers (W11).
	EventObservationRequested EventKind = "observation_requested"

	// EventStatusPublished records a new version of the status of the work, which only the cooperator publishes (K92).
	EventStatusPublished EventKind = "status_published"

	// EventContinuationAttached records the note of an earlier work attached to a new one at its creation (IMPL-071 Z7); it is no message of
	// a person and creates no task.
	EventContinuationAttached EventKind = "continuation_attached"

	// EventResourceRecorded records the copy of the work (D-143).
	EventResourceRecorded EventKind = "resource_recorded"

	// EventResourceReleasing records the intent to take the copy away: from it on no move needs the folder.
	EventResourceReleasing EventKind = "resource_releasing"

	// EventResourceReleased records a copy that is gone.
	EventResourceReleased EventKind = "resource_released"

	// EventResourceOpening records the intent to make the copy again from its branch.
	EventResourceOpening EventKind = "resource_opening"

	// EventResourceOpened records a copy made again, with its new identity and generation.
	EventResourceOpened EventKind = "resource_opened"

	// EventResourceReverted records an operation that stopped with a reason and left the resource as it was before it.
	EventResourceReverted EventKind = "resource_reverted"

	// EventResourceBlocked records the block of the folder with its reason.
	EventResourceBlocked EventKind = "resource_blocked"

	// EventResourceUnblocked records the owner's lifting of the block.
	EventResourceUnblocked EventKind = "resource_unblocked"

	// EventResourceSetting records a change of the setting of the work that takes the copy away when the work is finished.
	EventResourceSetting EventKind = "resource_setting"

	// EventResourceResult records what git says of the result of the copy (D-224).
	EventResourceResult EventKind = "resource_result"

	// EventDecisionNoted records one decision the cooperator wrote into the journal of the work (IMPL-071, D-147).
	EventDecisionNoted EventKind = "decision_noted"

	// EventDecisionsRevised records a revision of the journal: entries removed and entries added in one command.
	EventDecisionsRevised EventKind = "decisions_revised"

	// EventHandoffNoted records the handoff a participant left on its current attempt (IMPL-072 A4, D-148).
	EventHandoffNoted EventKind = "handoff_noted"

	// EventContinuationNoted records how the turn of an attempt began: in the session of its task or from the whole Work data (IMPL-072 A1).
	EventContinuationNoted EventKind = "continuation_noted"

	// EventSessionRenewRequested records that the cooperator asked for the next turn of a task to open a new session (IMPL-072, renew_session).
	EventSessionRenewRequested EventKind = "session_renew_requested"

	// EventSessionPolicySet records the policy the cooperator chose for a session of a task that reaches its budget (IMPL-072, session_policy).
	EventSessionPolicySet EventKind = "session_policy_set"

	// EventSessionUsageNoted records the size of the context of a turn as its CLI measured it (IMPL-072 A2).
	EventSessionUsageNoted EventKind = "session_usage_noted"

	// EventExchangeSent, EventExchangeReceived and EventExchangeSettled record an exchange between works (IMPL-072 A8): sent by this work,
	// received from another one, and the outcome of the delivery of one this work sent.
	EventExchangeSent     EventKind = "work_exchange_sent"
	EventExchangeReceived EventKind = "work_exchange_received"
	EventExchangeSettled  EventKind = "work_exchange_settled"
	// EventExchangeChanged records a step of the life of an exchange (IMPL-072 A8 step 4): shown to the receiving cooperator, a result accepted,
	// an exchange refused, or the state the other work reported in its receipt. EventExchangeAccepted records a request of another work taken as
	// a task of this one (accept_exchange); its item is that task.
	EventExchangeChanged  EventKind = "work_exchange_changed"
	EventExchangeAccepted EventKind = "work_exchange_accepted"
	// EventExchangeReceipt records the state the other work of an exchange reported in its receipt (IMPL-072 A8 step 4): the copy of this work moved
	// forward to it. A step the cooperator waits for wakes it (SignalWorkExchangeChanged).
	EventExchangeReceipt EventKind = "work_exchange_receipt"
)

// Event is one journal entry. Seq is consecutive within a work, ItemID names the
// item the entry concerns when there is one, CommandRef is the command that produced
// it and Origin tells who produced the command.
type Event struct {
	Seq        int64
	Kind       EventKind
	ItemID     string
	CommandRef string
	Origin     threadcore.Origin
}

// OutgoingKind names a request the work sends to the executor.
type OutgoingKind string

// Kinds of outgoing requests.
const (
	// OutgoingExecute asks the executor to start the attempt named by its execution request.
	OutgoingExecute OutgoingKind = "execute"

	// OutgoingCancel asks the executor to cancel the attempt named by its execution request.
	OutgoingCancel OutgoingKind = "cancel"

	// OutgoingExchange asks the work core to deliver the exchange named by ExecutionRequestID (the id of the exchange) to the other work it names
	// (IMPL-072 A8). It never reaches the executor.
	OutgoingExchange OutgoingKind = "exchange"

	// OutgoingExchangeReceipt asks the work core to tell the other work of the exchange named by ExecutionRequestID the state it has now in this
	// work (IMPL-072 A8 step 4), the way a delivery is told: once per state, a repeat changes nothing. It never reaches the executor.
	OutgoingExchangeReceipt OutgoingKind = "exchange_receipt"
)

// Outgoing is a request the store delivers to the executor. WorkID names the work
// the request belongs to (§9), ExecutionRequestID identifies the attempt, and Generation and ParticipantID tell which attempt of
// which executor the request concerns.
type Outgoing struct {
	Kind               OutgoingKind
	WorkID             string
	ExecutionRequestID string
	ItemID             string
	Generation         int64
	ParticipantID      string
}
