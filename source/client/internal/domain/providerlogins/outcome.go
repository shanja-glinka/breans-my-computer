package providerlogins

import (
	"slices"
	"time"
)

// ApplyOutcome records the typed outcome of one terminal attempt on the login with loginID and reports whether it changed
// that login's health. A success also makes the login the last one of its executor that completed a turn. An attempt ID is applied once: a repeated ID, or one of the last 64 remembered IDs, changes nothing,
// and so does an empty ID. An outcome is dropped, and changes nothing, when the login does not exist, when generation is not
// the login's current generation, when now is older than the observation already recorded under that generation, or when it
// is limited without an until. A success makes the login ready. A limit makes it limited until outcome.Until. A needs_login or
// needs_billing outcome makes it that state. A timeout counts a failure, and [failuresToFail] consecutive timeouts (one) make it
// failing for ten minutes; any other applied outcome resets the count. An unknown outcome changes no state. Every applied outcome releases
// the trial reservation of the login. The input registry is not changed.
func ApplyOutcome(reg Registry, loginID string, generation int64, attemptID string, outcome Outcome, now time.Time) (Registry, bool) {
	return ApplyOutcomeFor(reg, loginID, generation, attemptID, "", outcome, now)
}

// ApplyOutcomeFor is [ApplyOutcome] for an attempt of owner (see [Health.TrialOwner]): an applied outcome releases a trial reservation
// only when the reservation has no owner or is owner's own, so the outcome of a turn never frees the trial an interactive session holds.
func ApplyOutcomeFor(reg Registry, loginID string, generation int64, attemptID, owner string, outcome Outcome, now time.Time) (Registry, bool) {
	next := reg.clone()
	if attemptID == "" || slices.Contains(reg.Attempts, attemptID) {
		return next, false
	}
	next.Attempts = appendAttempt(next.Attempts, attemptID)
	i := indexOf(reg.Logins, loginID)
	if i < 0 {
		return next, false
	}
	l := reg.Logins[i]
	if generation != l.Generation {
		return next, false
	}
	h := healthOf(reg, l)
	if !h.ObservedAt.IsZero() && now.Before(h.ObservedAt) {
		return next, false
	}
	nh := Health{Generation: l.Generation, State: h.State, Until: h.Until, Reason: h.Reason, ObservedAt: now}
	switch outcome.Kind {
	case OutcomeSuccess:
		verified, settled := h.VerifiedAt, h.Settled
		switch {
		case verified.IsZero() || h.State != StateReady:
			verified, settled = now, false
		case !settled && now.Sub(verified) > 12*time.Second:
			// If the first success was too close to a refusal to order it
			// across two clocks, one later real attempt supplies fresh proof.
			verified, settled = now, true
		}
		nh = Health{Generation: l.Generation, State: StateReady, ObservedAt: now, VerifiedAt: verified, Settled: settled}
		next.LastSucceeded[l.Executor] = l.ID
	case OutcomeLimited:
		if outcome.Until.IsZero() {
			return next, false
		}
		nh = Health{Generation: l.Generation, State: StateLimited, Until: outcome.Until, Reason: outcome.Reason, ObservedAt: now}
	case OutcomeNeedsLogin:
		nh = Health{Generation: l.Generation, State: StateNeedsLogin, Reason: outcome.Reason, ObservedAt: now}
	case OutcomeNeedsBilling:
		nh = Health{Generation: l.Generation, State: StateNeedsBilling, Reason: outcome.Reason, ObservedAt: now}
	case OutcomeTimeout:
		nh.Failures = h.Failures + 1
		if nh.Failures >= failuresToFail {
			nh.State = StateFailing
			nh.Until = now.Add(failingHold)
			nh.Reason = string(OutcomeTimeout)
		}
	case OutcomeUnknown:
		nh.ObservedAt = h.ObservedAt
		nh.VerifiedAt, nh.Settled = h.VerifiedAt, h.Settled
		nh.Failures = h.Failures
	default:
		return next, false
	}
	if h.TrialReserved && h.TrialOwner != "" && h.TrialOwner != owner && nh.State == StateUnchecked {
		// Another owner's trial is still under way on this login: an outcome that leaves the login unchecked keeps it reserved.
		nh.TrialReserved, nh.TrialOwner = true, h.TrialOwner
	}
	next.Health[l.ID] = nh
	return next, true
}

// appendAttempt appends id to ids and keeps only the last maxAttempts entries.
func appendAttempt(ids []string, id string) []string {
	ids = append(ids, id)
	if n := len(ids) - maxAttempts; n > 0 {
		ids = append([]string(nil), ids[n:]...)
	}
	return ids
}
