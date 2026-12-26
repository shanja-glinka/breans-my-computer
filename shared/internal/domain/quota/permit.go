package quota

import (
	"errors"
	"fmt"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerconnection"
)

// Ledger states of one reservation.
const (
	StateReserved   = "reserved"
	StateDispatched = "dispatched"
	StateSettled    = "settled"
	StateReleased   = "released"
	StateUnknown    = "unknown"
)

// OriginMessenger marks ledger entries of Messenger tasks (D-72: the
// conversation owner pays).
const OriginMessenger = "messenger"

// OriginWork marks ledger entries of Work runs on the owner's own computer
// (IMPL-067 B3): the reservation costs nothing and names the owner as payer.
const OriginWork = "work"

// OriginPoolDraft marks ledger entries of turns of the pool-setup cooperator
// (IMPL-067 slice 9): the person who acted pays.
const OriginPoolDraft = "pool_draft"

// MessengerKey is the ledger key of a Messenger task.
func MessengerKey(taskID string) string { return "msg:" + taskID }

// Permit errors (MSA-A01).
var (
	// ErrPermitHeld reports a permit already issued to another attempt.
	ErrPermitHeld = errors.New("permit held by another attempt")
	// ErrPermitDenied reports a released or settled reservation: a new
	// dispatch needs a new authorization of the origin (MSA-T01).
	ErrPermitDenied = errors.New("permit denied")
	// ErrPermitAttemptFenced denies the old attempt while leaving the reservation available for a new attempt.
	ErrPermitAttemptFenced = fmt.Errorf("attempt fenced by no-send: %w", ErrPermitDenied)
	// ErrPermitState reports a transition the ledger state does not allow.
	ErrPermitState = errors.New("permit state does not allow this")
	// ErrNoSendProof reports a return without a no-send proof.
	ErrNoSendProof = errors.New("permit return requires no_send proof")
	// ErrStaleAttempt reports a receipt of an attempt that does not hold
	// the permit (an old fence).
	ErrStaleAttempt = errors.New("receipt of an attempt that does not hold the permit")
	// ErrReservationNotFound reports an unknown reservation key.
	ErrReservationNotFound = errors.New("quota reservation not found")
)

// MessengerReservation asks to reserve the payer's budget for one task.
type MessengerReservation struct {
	TaskID         string
	ConversationID string
	PayerID        string
	InitiatorID    string
	AgentID        string
	Executor       string
	Model          string
	// OwnerComputerOnly marks a task that runs on the owner's computer and nowhere else (D-158 item 6, a scheduled commission
	// run): it is funded as an own-computer run whatever the conversation's own choice is, so it holds no ordinary credits.
	OwnerComputerOnly bool
	SystemOnly        bool
	PersonalChat      bool
	GroupChat         bool
	PlatformSchedule  *providerconnection.PlatformSchedule
}

// Validate checks required identifiers.
func (m MessengerReservation) Validate() error {
	if m.TaskID == "" || m.ConversationID == "" || m.PayerID == "" || m.InitiatorID == "" || m.AgentID == "" || m.Executor == "" ||
		((m.SystemOnly || m.PersonalChat) && m.InitiatorID != m.PayerID) ||
		(m.GroupChat && (m.PersonalChat || m.SystemOnly)) ||
		(m.SystemOnly && (m.OwnerComputerOnly || m.PlatformSchedule != nil)) ||
		(m.PlatformSchedule != nil && (m.OwnerComputerOnly || m.InitiatorID != m.PayerID || m.PlatformSchedule.Validate() != nil)) {
		return ErrInvalid
	}
	return nil
}

// Entry is the permit view of one ledger entry.
type Entry struct {
	Key          string
	PayerID      string
	State        string
	AttemptID    string
	SpecDigest   string
	Reserved     int64
	IssuedAt     time.Time
	ReceiptID    string
	Replayed     bool
	Microcredits int64
	// SessionKey binds dispatch rechecks to the original logical agent session.
	SessionKey string

	// FencedAttemptID names the attempt whose no-send the return recorded or found recorded with this answer; it is empty for every other answer.
	FencedAttemptID string
	// ContinuedChatJobID identifies the new holder verified by a no-send return.
	ContinuedChatJobID string
}

// ContinuedChatReturn identifies a Messenger task and its replacement Chat job for a no-send return.
type ContinuedChatReturn struct {
	Key, AttemptID, TaskID, BudgetOwnerID, ChatJobID string
}

// PermitRequest asks to turn a reservation into a dispatch permit.
type PermitRequest struct {
	Key           string
	AttemptID     string
	JobID         string
	SpecDigest    string
	BudgetOwnerID string
	// SessionKey is the logical agent session of a thread turn (AP-I01).
	SessionKey string
	// Executor and Model record the runtime of an entry reserved without it.
	Executor, Model string
	// Authority and Route bind a PC dispatch to immutable scope and a chosen route.
	// Nil preserves legacy issue bookkeeping until the origin's PC cutover.
	Authority *providerconnection.RouteRequest
	Route     *providerconnection.Route
}

// Validate checks required fields.
func (p PermitRequest) Validate() error {
	if p.Key == "" || p.AttemptID == "" || p.SpecDigest == "" || p.BudgetOwnerID == "" {
		return ErrInvalid
	}
	if (p.Authority == nil) != (p.Route == nil) {
		return ErrInvalid
	}
	if p.Authority != nil {
		if p.JobID == "" || p.Authority.ValidateSelection(*p.Route) != nil || p.Executor != p.Route.Executor || p.Model != p.Route.Model {
			return ErrInvalid
		}
	}
	return nil
}

// DispatchRequest asks whether an already-held permit may perform a new send.
// Every immutable authority field must equal the binding saved by IssuePermit.
type DispatchRequest struct {
	Key, AttemptID, JobID, SpecDigest string
	Authority                         providerconnection.RouteRequest
	Route                             providerconnection.Route
}

// Validate requires a complete, generation-bound dispatch authorization.
func (p DispatchRequest) Validate() error {
	if p.Key == "" || p.AttemptID == "" || p.JobID == "" || p.SpecDigest == "" {
		return ErrInvalid
	}
	if p.Authority.ValidateSelection(p.Route) != nil {
		return ErrInvalid
	}
	return nil
}

// Settlement records measured usage of one receipt.
type Settlement struct {
	Key       string
	AttemptID string
	ReceiptID string
	Executor  string
	Model     string
	Usage     []byte
}
