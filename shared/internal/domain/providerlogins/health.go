package providerlogins

import "time"

// State is the health of one login as the host last recorded it under the login's current generation.
type State string

const (
	// StateReady is a login that completed a turn, or whose limit has passed.
	StateReady State = "ready"
	// StateUnchecked is a login whose health is not proven; one trial turn decides it.
	StateUnchecked State = "unchecked"
	// StateLimited is a login the provider refused for its usage limit until Health.Until.
	StateLimited State = "limited"
	// StateFailing is a login whose provider connection failed repeatedly until Health.Until.
	StateFailing State = "failing"
	// StateNeedsLogin is a login the owner must sign in to again.
	StateNeedsLogin State = "needs_login"
	// StateNeedsBilling is a login whose provider refused the turns for billing.
	StateNeedsBilling State = "needs_billing"
	// StateNeedsConfirm is a login whose binding changed and waits for the owner to confirm it on the computer.
	StateNeedsConfirm State = "needs_confirm"
	// StateDisabled is a login the owner switched off.
	StateDisabled State = "disabled"
)

// failingHold is how long a login stays failing after a provider connection failure.
const failingHold = 10 * time.Minute

// failuresToFail is how many consecutive provider connection failures make a login failing. One: the turns leave a login on its first
// silence, and D-192 item 13 marks the login they left («Not responding», skipped for a while), so the window never shows a login the turns left
// as ready or unchecked (IMPL-087 live r3).
const failuresToFail = 1

// Health is the recorded health of one login. Generation is the login generation it applies to; ObservedAt is when the host
// observed it; TrialReserved is true while the one trial turn of an unchecked login is running.
type Health struct {
	Generation    int64
	State         State
	Until         time.Time
	Reason        string
	Failures      int
	TrialReserved bool
	// TrialOwner names who holds TrialReserved when it is not a turn: an interactive session of the computer ("ws:<session>:<command>",
	// IMPL-087 sessions v1). Only an outcome or a release of the same owner frees such a reservation; a turn's outcome leaves it.
	TrialOwner string `json:",omitempty"`
	ObservedAt time.Time
	// VerifiedAt starts a period of successful use. Eligibility after a hold is not a successful attempt.
	VerifiedAt time.Time `json:",omitzero"`
	// Settled records one subsequent success beyond the two clocks' uncertainty.
	// Once settled, normal successful turns do not advance the proof on each poll.
	Settled bool `json:",omitempty"`
}

// OutcomeKind is the typed result of one terminal attempt on a login.
type OutcomeKind string

const (
	// OutcomeSuccess means the turn completed on the login.
	OutcomeSuccess OutcomeKind = "success"
	// OutcomeLimited means the provider refused the turn for its usage limit until Outcome.Until.
	OutcomeLimited OutcomeKind = "limited"
	// OutcomeNeedsLogin means the provider refused the login itself, so the owner must sign in again.
	OutcomeNeedsLogin OutcomeKind = "needs_login"
	// OutcomeNeedsBilling means the provider refused the turn for billing.
	OutcomeNeedsBilling OutcomeKind = "needs_billing"
	// OutcomeTimeout means the provider connection failed with a typed network cause.
	OutcomeTimeout OutcomeKind = "timeout"
	// OutcomeUnknown means the turn ended without a typed cause; it changes no health.
	OutcomeUnknown OutcomeKind = "unknown"
)

// Outcome is the typed result of one attempt that [ApplyOutcome] records. Until is required for OutcomeLimited; Reason is a
// short code kept for the owner and is not a message from the provider.
type Outcome struct {
	Kind   OutcomeKind
	Until  time.Time
	Reason string
}

// blocked reports whether a state keeps a login out of the announcement, because only the owner can unblock it.
func blocked(s State) bool {
	switch s {
	case StateNeedsLogin, StateNeedsBilling, StateNeedsConfirm, StateDisabled:
		return true
	}
	return false
}

// effectiveState is the state a login has at now: a limited or failing login whose until has come counts as ready, which is
// the lazy check that needs no timer.
func effectiveState(h Health, now time.Time) State {
	if (h.State == StateLimited || h.State == StateFailing) && !now.Before(h.Until) {
		return StateReady
	}
	return h.State
}
