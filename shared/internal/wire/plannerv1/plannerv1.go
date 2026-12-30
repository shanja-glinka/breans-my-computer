package plannerv1

import (
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// ServicePlanner is the machine issuer of the Planner; the pair key it shares with Messenger is PLANNER_MESSENGER_KEY on both sides.
const ServicePlanner = "breans.planner"

// RouteClass is the machine route class of the Planner routes.
const RouteClass = "planner"

// PathSchedulesList is the route that returns one page of schedules of a kind or of the handoff backlog of an epoch.
const PathSchedulesList = wire.MachinePathPrefix + "planner/schedules:list"

// PathSchedulesMarks is the route that returns one mark for each schedule kind, which changes with any schedule of the kind.
const PathSchedulesMarks = wire.MachinePathPrefix + "planner/schedules:marks"

// PathWakesApply is the route that applies one due wake.
const PathWakesApply = wire.MachinePathPrefix + "planner/wakes:apply"

// PathOwnershipRenew is the route that extends the scheduler lease of the Planner that owns the epoch.
const PathOwnershipRenew = wire.MachinePathPrefix + "planner/ownership:renew"

// ModePlanner is the scheduler mode in which the Planner owns the deadlines of the epoch named in the response.
const ModePlanner = "planner"

// KindAssignment is the schedule kind of an assistant assignment.
const KindAssignment = "assignment"

// KindCommission is the schedule kind of a standing commission, native ones included.
const KindCommission = "commission"

// KindOwnerMessagePlan is the schedule kind of an exact plan made from an owner message; its grace is short, so it goes first.
const KindOwnerMessagePlan = "owner_message_plan"

// KindReactionWatch is the schedule kind of a reaction watch.
const KindReactionWatch = "reaction_watch"

// KindFeedback is the schedule kind of an initiative feedback reaction.
const KindFeedback = "feedback"

// KindLoopReaction is the schedule kind of a reaction batch of a running loop.
const KindLoopReaction = "loop_reaction"

// KindInitiative is the schedule kind of an assistant initiative tick.
const KindInitiative = "initiative"

// KindNoticeRetry is the schedule kind of a pending assignment notice that waits for its window.
const KindNoticeRetry = "notice_retry"

// KindReminder is the schedule kind of a reminder the owner asked for; its slot is one occurrence, sent late rather than never.
const KindReminder = "reminder"

// StatusAccepted is the wake outcome of a wake that created its task; the slot is consumed.
const StatusAccepted = "accepted"

// StatusQuiet is the wake outcome of a wake whose slot found nothing to say; the slot is consumed.
const StatusQuiet = "quiet"

// StatusRejected is the wake outcome of a wake refused before any input was created; the slot is consumed.
const StatusRejected = "rejected"

// StatusDelivered is the wake outcome of a wake that published its message without a task; the slot is consumed.
const StatusDelivered = "delivered"

// StatusObsolete is the wake outcome of a wake whose revision is no longer current; it consumes nothing.
const StatusObsolete = "obsolete"

// StatusRetryAt is the wake outcome that asks for the same wake again at RetryAt; it consumes nothing.
const StatusRetryAt = "retry_at"

// StatusInactiveEpoch is the wake outcome of a wake of an epoch that is no longer the active one; it consumes nothing.
const StatusInactiveEpoch = "inactive_epoch"

// StatusReceiptMissing confirms a receipt-only lookup found no receipt after the requested epoch was retired.
const StatusReceiptMissing = "receipt_missing"

// ListSchedulesRequest asks Messenger for one page of schedules. With Kind set it lists the current intents of that
// kind ordered by PlanID. Handoff lists the backlog Messenger froze for Epoch and requires Kind to be empty. After is
// the Next cursor of the previous page, empty for the first. Limit is between 1 and MaxPageSize. See the package contract.
type ListSchedulesRequest struct {
	wire.Header
	Kind    string `json:"kind,omitempty"`
	After   string `json:"after,omitempty"`
	Limit   int    `json:"limit"`
	Epoch   int64  `json:"epoch,omitempty"`
	Handoff bool   `json:"handoff,omitempty"`
}

// ListSchedulesResponse is one page with the scheduler state Messenger holds. Mode is ModePlanner; Epoch
// and LeaseUntil describe the lease. LeaseToken is replayed on an initial handoff probe; Next is empty on the last page.
type ListSchedulesResponse struct {
	wire.Header
	Mode       string    `json:"mode"`
	Epoch      int64     `json:"epoch"`
	LeaseUntil time.Time `json:"leaseUntil,omitzero"`
	LeaseToken string    `json:"leaseToken,omitempty"`
	Items      []Intent  `json:"items"`
	Next       string    `json:"next,omitempty"`
}

// ScheduleMarksRequest asks Messenger for the marks of the current schedules.
type ScheduleMarksRequest struct {
	wire.Header
}

// ScheduleMarksResponse carries one opaque mark for each kind that has current schedules, and the active epoch. Equal marks of a kind mean
// that no schedule of it was added, changed or removed in between, so a sweep the Planner completed under the mark still holds.
type ScheduleMarksResponse struct {
	wire.Header
	Epoch int64             `json:"epoch"`
	Marks map[string]string `json:"marks"`
}

// Intent is one schedule Messenger publishes. Revision starts at 1 and changes with every edit of the slot; SlotID
// stays the same for an edit and changes for a new period or a new explicit time. PlanID has the form
// PlanIDPrefix(Kind) followed by the canonical key list. The initiative fields are read only for KindInitiative.
type Intent struct {
	Kind           string    `json:"kind"`
	PlanID         string    `json:"planId"`
	SlotID         string    `json:"slotId"`
	Revision       int64     `json:"revision"`
	DueAt          time.Time `json:"dueAt,omitzero"`
	EligibleAt     time.Time `json:"eligibleAt,omitzero"`
	ExpiresAt      time.Time `json:"expiresAt,omitzero"`
	ConversationID string    `json:"conversationId,omitempty"`
	OwnerID        string    `json:"ownerId,omitempty"`
	AgentID        string    `json:"agentId,omitempty"`
	Traceparent    string    `json:"traceparent,omitempty"`
	// BehaviorVersion is the pinned behavior version of the agent of an initiative.
	BehaviorVersion int64 `json:"behaviorVersion,omitempty"`
	// X05 is the effective owner level of the initiative (1 to 5); 1 or any other value turns it off.
	X05 int `json:"x05,omitempty"`
	// FeedbackRevision is the revision of the owner's feedback on the initiative.
	FeedbackRevision int64 `json:"feedbackRevision,omitempty"`
	// BackoffStep is the number of owner rejections of the initiative, from 0 to 2; see InitiativeDue.
	BackoffStep int `json:"backoffStep,omitempty"`
	// AnchorAt is the first moment the initiative became eligible; it counts before the first slot.
	AnchorAt time.Time `json:"anchorAt,omitzero"`
	// LastSlotAt is the nominal time of the last initiative slot; the next slot counts from it.
	LastSlotAt time.Time `json:"lastSlotAt,omitzero"`
}

// WakeRequest applies one due wake of Epoch. A transport failure is repeated with the same request, and Messenger
// answers the same way for a wake it has already decided.
type WakeRequest struct {
	wire.Header
	Epoch       int64     `json:"epoch"`
	Kind        string    `json:"kind"`
	PlanID      string    `json:"planId"`
	SlotID      string    `json:"slotId"`
	Revision    int64     `json:"revision"`
	DueAt       time.Time `json:"dueAt"`
	Traceparent string    `json:"traceparent,omitempty"`
	// ReceiptOnly authorizes lookup of an existing consumption receipt without applying the wake.
	ReceiptOnly bool `json:"receiptOnly,omitempty"`
}

// WakeResponse reports the outcome of one wake (see the Status constants). TaskID is set when a task was created, MessageID for
// StatusDelivered, Reason for StatusRejected, RetryAt for StatusRetryAt, and CurrentIntent may carry the current schedule for an obsolete wake.
type WakeResponse struct {
	wire.Header
	Status        string    `json:"status"`
	TaskID        string    `json:"taskId,omitempty"`
	MessageID     string    `json:"messageId,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	Replay        bool      `json:"replay,omitempty"`
	RetryAt       time.Time `json:"retryAt,omitzero"`
	CurrentIntent *Intent   `json:"currentIntent,omitempty"`
}

// OwnershipRenewRequest extends the lease of Epoch for the holder of LeaseToken. The Planner sets HandoffComplete only
// after it has read and stored the whole backlog of the epoch. A stale token answers wire.CodeStaleFence and an epoch
// that is no longer active answers wire.CodeStaleAuthorityEpoch.
type OwnershipRenewRequest struct {
	wire.Header
	Epoch           int64  `json:"epoch"`
	LeaseToken      string `json:"leaseToken"`
	HandoffComplete bool   `json:"handoffComplete"`
	// HoldUntil is the earliest of Planner's coordination, scheduler lease and exact-sweep freshness deadlines.
	// Messenger checks it against its current database time under the fence immediately before renewing.
	HoldUntil time.Time `json:"holdUntil"`
}

// OwnershipRenewResponse reports the lease Messenger granted. Mode is ModePlanner while the lease is still this Planner's.
type OwnershipRenewResponse struct {
	wire.Header
	Mode       string    `json:"mode"`
	Epoch      int64     `json:"epoch"`
	LeaseUntil time.Time `json:"leaseUntil"`
}
