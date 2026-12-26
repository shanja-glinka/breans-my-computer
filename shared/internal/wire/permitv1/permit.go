package permitv1

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Routes served by Core.
const (
	IssuePath            = wire.MachinePathPrefix + "permit:issue"
	LookupPath           = wire.MachinePathPrefix + "permit:lookup"
	ReturnPath           = wire.MachinePathPrefix + "permit:return"
	SettlePath           = wire.MachinePathPrefix + "usage:settle"
	ReserveMessengerPath = wire.MachinePathPrefix + "ledger:reserve-messenger"
	ReleaseMessengerPath = wire.MachinePathPrefix + "ledger:release-messenger"
	// CheckDispatchPath repeats current route authorization before a new send.
	CheckDispatchPath = wire.MachinePathPrefix + "permit:check-dispatch"
	// RouteClass is the service assertion route of permit and settle calls.
	RouteClass = "permit"
	// LedgerRouteClass is the service assertion route of Messenger ledger calls.
	LedgerRouteClass = "ledger"
)

// Ledger states mirrored from Core's agent_quota_ledger.
const (
	StateReserved   = "reserved"
	StateDispatched = "dispatched"
	StateSettled    = "settled"
	StateReleased   = "released"
	StateUnknown    = "unknown"
)

// ProofNoSend is the only accepted proof for returning a permit.
const ProofNoSend = "no_send"

// ErrNoSendNeedsReconciliation reports a stored no-send settlement that needs operator reconciliation.
var ErrNoSendNeedsReconciliation = errors.New("no-send settlement needs reconciliation")

// MessengerReservationKey is the ledger key of a Messenger task: "msg:<taskId>".
func MessengerReservationKey(taskID string) string { return "msg:" + taskID }

// IssueRequest converts a reserved ledger entry into a permit for one
// attempt and spec digest. Same attempt and digest return the previous
// permit (Replayed). Refusals are wire errors, never a 200: another
// attempt holds it → permit_held; released/settled → permit_denied
// (MSA-T01); disabled policy or revoked grant → quota_unavailable;
// BudgetOwnerID other than the ledger payer → forbidden.
type IssueRequest struct {
	wire.Header
	ReservationKey string `json:"reservationKey"`
	AttemptID      string `json:"attemptId"`
	JobID          string `json:"jobId"`
	SpecDigest     string `json:"specDigest"`
	BudgetOwnerID  string `json:"budgetOwnerId"`
	// SessionKey is the logical agent session of a thread turn; Core refuses
	// the permit with agent_disabled when its agent was disabled before the
	// turn started (AP-I01). Empty for runs that belong to no agent session.
	SessionKey string `json:"sessionKey,omitempty"`
	// Executor and Model are the runtime the job was submitted with; a ledger
	// entry reserved without them (thread turns) records them at issue so
	// settlement uses the reserved tariff.
	Executor      string                  `json:"executor,omitempty"`
	Model         string                  `json:"model,omitempty"`
	Authority     *wire.ProviderAuthority `json:"authority,omitempty"`
	SelectedRoute *wire.ProviderRoute     `json:"selectedRoute,omitempty"`
}

// CheckDispatchRequest binds a new send to an already-issued permit and the full
// immutable origin authority. A historical issue replay cannot bypass this check.
type CheckDispatchRequest struct {
	wire.Header
	ReservationKey string                  `json:"reservationKey"`
	AttemptID      string                  `json:"attemptId"`
	JobID          string                  `json:"jobId"`
	SpecDigest     string                  `json:"specDigest"`
	Authority      *wire.ProviderAuthority `json:"authority"`
	SelectedRoute  *wire.ProviderRoute     `json:"selectedRoute"`
}

// DispatchAllowed is the safe answer for an authorized exact attempt.
type DispatchAllowed struct {
	wire.Header
	Decision       string `json:"decision"`
	ReservationKey string `json:"reservationKey"`
	AttemptID      string `json:"attemptId"`
	SpecDigest     string `json:"specDigest"`
}

// DecisionAllowed is the only successful new-send authorization.
const DecisionAllowed = "allowed"

// DecisionIssued is the only Decision of a successful issue.
const DecisionIssued = "issued"

// Permit is the product authorization of exactly one attempt. PermitID is
// the ledger entry id; State is dispatched.
type Permit struct {
	wire.Header
	Decision       string    `json:"decision"`
	PermitID       string    `json:"permitId"`
	ReservationKey string    `json:"reservationKey"`
	AttemptID      string    `json:"attemptId"`
	SpecDigest     string    `json:"specDigest"`
	State          string    `json:"state"`
	IssuedAt       time.Time `json:"issuedAt"`
	Replayed       bool      `json:"replayed"`
}

// LookupRequest resolves a lost issue answer without a new charge (MSA-T02).
type LookupRequest struct {
	wire.Header
	ReservationKey string `json:"reservationKey"`
	AttemptID      string `json:"attemptId"`
}

// LookupResponse reports the ledger state; Held is true when the permit is
// dispatched for exactly this attempt.
type LookupResponse struct {
	wire.Header
	ReservationKey string `json:"reservationKey"`
	State          string `json:"state"`
	AttemptID      string `json:"attemptId,omitempty"`
	SpecDigest     string `json:"specDigest,omitempty"`
	Held           bool   `json:"held"`
}

// ReturnRequest fences a proven unsent attempt with Proof == [ProofNoSend].
// It returns the holding attempt to reserved or confirms an existing fence.
// A verified replacement Messenger Chat holder keeps its permit.
type ReturnRequest struct {
	wire.Header
	ReservationKey string `json:"reservationKey"`
	AttemptID      string `json:"attemptId"`
	Proof          string `json:"proof"`
	// ContinuedChatJobID requests verification of the different holder of this Messenger reservation.
	ContinuedChatJobID string `json:"continuedChatJobId,omitempty"`
	TaskID             string `json:"taskId,omitempty"`
	BudgetOwnerID      string `json:"budgetOwnerId,omitempty"`
}

// SettleRequest records measured usage once per ReceiptID. Usage has the
// runner usage JSON shape read by Core's tariff; incomplete measurement
// ends in state unknown. Only the attempt holding the permit settles; a
// receipt of another attempt is stale_fence. Executor and Model are
// informational: Core prices with the reserved executor and model.
type SettleRequest struct {
	wire.Header
	ReservationKey string          `json:"reservationKey"`
	AttemptID      string          `json:"attemptId"`
	ReceiptID      string          `json:"receiptId"`
	Executor       string          `json:"executor"`
	Model          string          `json:"model"`
	Usage          json.RawMessage `json:"usage"`
}

// LedgerState is the answer of return, settle and release. FencedAttemptID is set only by a return that committed the no-send
// record of the attempt it names (IMPL-083 B); a loop relay accepts nothing else as its acknowledgement.
type LedgerState struct {
	wire.Header
	ReservationKey  string `json:"reservationKey"`
	State           string `json:"state"`
	Replayed        bool   `json:"replayed"`
	FencedAttemptID string `json:"fencedAttemptId,omitempty"`
	// ContinuedChatJobID names the verified replacement holder when Core only fenced the old attempt.
	ContinuedChatJobID string `json:"continuedChatJobId,omitempty"`
}

// ReserveMessengerRequest reserves the conversation owner's budget for one
// task (D-72: payer is the owner). Idempotent by TaskID. A disabled policy
// or exhausted window is quota_unavailable; the message stays accepted.
type ReserveMessengerRequest struct {
	wire.Header
	TaskID         string `json:"taskId"`
	ConversationID string `json:"conversationId"`
	PayerID        string `json:"payerId"`
	InitiatorID    string `json:"initiatorId"`
	AgentID        string `json:"agentId"`
	Executor       string `json:"executor"`
	Model          string `json:"model"`
	// OwnerComputerOnly marks a scheduled commission task (D-158 item 6): it runs on the owner's computer only, so it is
	// reserved as an own-computer run and holds no ordinary credits; absent for every other task.
	OwnerComputerOnly bool                   `json:"ownerComputerOnly,omitempty"`
	SystemOnly        bool                   `json:"systemOnly,omitempty"`
	PersonalChat      bool                   `json:"personalChat,omitempty"`
	GroupChat         bool                   `json:"groupChat,omitempty"`
	PlatformSchedule  *wire.PlatformSchedule `json:"platformSchedule,omitempty"`
}

// MessengerReservation is the result of a Messenger reservation.
type MessengerReservation struct {
	wire.Header
	ReservationKey string `json:"reservationKey"`
	State          string `json:"state"`
	Microcredits   int64  `json:"microcredits"`
	Replayed       bool   `json:"replayed"`
}

// ReleaseMessengerRequest releases a still reserved Messenger entry, e.g.
// when the task is cancelled before any permit. A dispatched entry is
// invalid_state: only settlement or a no-send return ends it.
type ReleaseMessengerRequest struct {
	wire.Header
	TaskID string `json:"taskId"`
	Reason string `json:"reason"`
}
