package orchestration

import (
	"errors"
	"fmt"
)

// State is one of the twelve job states of spec 05 (§5.2 of the design).
type State string

// Job states. Terminal states are Completed, Failed and Cancelled;
// OutcomeUnknown and ReconciliationRequired keep holds until reconciled.
const (
	StateQueued                 State = "queued"
	StateWaitingAuthorization   State = "waiting_authorization"
	StateWaitingCapacity        State = "waiting_capacity"
	StateReserved               State = "reserved"
	StateStarting               State = "starting"
	StateDispatched             State = "dispatched"
	StateRunning                State = "running"
	StateCompleted              State = "completed"
	StateFailed                 State = "failed"
	StateCancelled              State = "cancelled"
	StateOutcomeUnknown         State = "outcome_unknown"
	StateReconciliationRequired State = "reconciliation_required"
)

// Terminal reports whether no further transition may leave s.
func (s State) Terminal() bool {
	return s == StateCompleted || s == StateFailed || s == StateCancelled
}

// PossiblySent reports whether an external send may have happened in s, so
// holds may be released only by proof of no-send or by settlement.
func (s State) PossiblySent() bool {
	return s == StateDispatched || s == StateRunning || s == StateOutcomeUnknown || s == StateReconciliationRequired
}

// Event is a fact that moves a job between states.
type Event string

// Events of the job state machine, one per row of §5.2.
const (
	EventNoCapacity     Event = "no_capacity"
	EventAdmitted       Event = "admitted"
	EventPermitIssued   Event = "permit_issued"
	EventPermitDenied   Event = "permit_denied"
	EventPermitTimeout  Event = "permit_timeout"
	EventDispatchingAck Event = "dispatching_ack"
	EventStartExpired   Event = "start_expired"
	EventFirstEvent     Event = "first_event"
	EventResult         Event = "result"
	EventNoSendRetry    Event = "no_send_retry"
	EventNoSendFinal    Event = "no_send_final"
	EventErrorAfterSend Event = "error_after_send"
	EventLeaseLost      Event = "lease_lost"
	// EventLeaseRegained restores a live Work attempt or conversation job leg after an interruption in heartbeats.
	EventLeaseRegained   Event = "lease_regained"
	EventRecoveredNoSend Event = "recovered_no_send"
	// EventNoSendCancelled is a proven no-send of a job whose cancellation is pending:
	// the cancellation completes instead of a retry, a final failure or a requeue (V1).
	EventNoSendCancelled  Event = "no_send_cancelled"
	EventUnresolved       Event = "unresolved"
	EventCancel           Event = "cancel"
	EventCancelled        Event = "cancelled"
	EventDependencyFailed Event = "dependency_failed"
	EventReauthorized     Event = "reauthorized"
	EventDeadlineExpired  Event = "deadline_expired"
	// EventWorkerUnavailable ends a job whose pinned worker is definitively
	// unusable before any attempt exists (D-92 item 4); nothing is held.
	EventWorkerUnavailable Event = "worker_unavailable"
)

// ErrInvalidTransition reports an event that is not allowed in the current
// state; callers treat it as a lost race, never as a reason to force a state.
var ErrInvalidTransition = errors.New("invalid job transition")

type edge struct {
	from  State
	event Event
}

// transitions is built by a function instead of a package variable so the
// table stays immutable and the package keeps no globals.
func transitions() map[edge]State {
	t := map[edge]State{}
	add := func(to State, event Event, from ...State) {
		for _, f := range from {
			t[edge{f, event}] = to
		}
	}
	add(StateWaitingCapacity, EventNoCapacity, StateQueued, StateWaitingCapacity)
	add(StateReserved, EventAdmitted, StateQueued, StateWaitingCapacity)
	add(StateStarting, EventPermitIssued, StateReserved)
	add(StateWaitingAuthorization, EventPermitDenied, StateReserved)
	add(StateWaitingCapacity, EventPermitTimeout, StateReserved)
	add(StateQueued, EventReauthorized, StateWaitingAuthorization)
	add(StateDispatched, EventDispatchingAck, StateStarting)
	add(StateQueued, EventStartExpired, StateStarting)
	add(StateRunning, EventFirstEvent, StateDispatched)
	// A late authentic result of the job's own attempt resolves an unknown
	// outcome; results of older fences never reach this table.
	// Late authentic receipts of the job's own fence also end a job that
	// reconciliation already parked: the proof is the same whichever state
	// the holder waits in, so a late result must not be stored and skipped.
	add(StateCompleted, EventResult, StateDispatched, StateRunning, StateOutcomeUnknown, StateReconciliationRequired)
	add(StateQueued, EventNoSendRetry, StateDispatched, StateRunning, StateStarting)
	// A recovered no-send of an unknown outcome ends the job too when it closes the circle of provider logins (IMPL-087 F04).
	add(StateFailed, EventNoSendFinal, StateDispatched, StateRunning, StateStarting, StateOutcomeUnknown)
	add(StateFailed, EventErrorAfterSend, StateDispatched, StateRunning, StateOutcomeUnknown, StateReconciliationRequired)
	add(StateOutcomeUnknown, EventLeaseLost, StateDispatched, StateRunning)
	add(StateRunning, EventLeaseRegained, StateOutcomeUnknown, StateReconciliationRequired)
	add(StateQueued, EventRecoveredNoSend, StateOutcomeUnknown)
	add(StateCancelled, EventNoSendCancelled, StateStarting, StateDispatched, StateRunning, StateOutcomeUnknown, StateReconciliationRequired)
	add(StateReconciliationRequired, EventUnresolved, StateOutcomeUnknown)
	add(StateCancelled, EventCancel, StateQueued, StateWaitingAuthorization, StateWaitingCapacity, StateReserved, StateStarting)
	// A possibly sent job only records the request; the host stops the process
	// and the job ends through EventCancelled, a result or a lost lease.
	add(StateDispatched, EventCancel, StateDispatched)
	add(StateRunning, EventCancel, StateRunning)
	add(StateOutcomeUnknown, EventCancel, StateOutcomeUnknown)
	add(StateReconciliationRequired, EventCancel, StateReconciliationRequired)
	add(StateCancelled, EventCancelled, StateDispatched, StateRunning, StateOutcomeUnknown, StateReconciliationRequired)
	add(StateFailed, EventDependencyFailed, StateQueued, StateWaitingCapacity)
	add(StateFailed, EventDeadlineExpired, StateQueued, StateWaitingCapacity, StateWaitingAuthorization)
	add(StateFailed, EventWorkerUnavailable, StateQueued, StateWaitingCapacity)
	return t
}

// Transition returns the state that event leads to from from, or
// ErrInvalidTransition. It is the only place that decides job transitions.
func Transition(from State, event Event) (State, error) {
	to, ok := transitions()[edge{from, event}]
	if !ok {
		return from, fmt.Errorf("%w: %s on %s", ErrInvalidTransition, event, from)
	}
	return to, nil
}
