package plannerv1

import "time"

const (
	// LeaseDuration is the longest scheduler lease Messenger grants.
	LeaseDuration = 15 * time.Second
	// ExactGrace is the time between nominal due and expiry of an exact plan.
	ExactGrace = 5 * time.Minute
	// ExactGraceMargin is the time left for bridge failover before the nearest exact grace.
	ExactGraceMargin = 90 * time.Second
	// ExactPressureLimit is the pilot limit on due and near exact obligations.
	ExactPressureLimit = 128
)

// initiativeInterval returns the base interval between initiative slots for an owner level of 2 to 5. Level 1 and
// every other value have no interval: the initiative is off.
func initiativeInterval(level int) time.Duration {
	switch level {
	case 2:
		return 24 * time.Hour
	case 3:
		return 6 * time.Hour
	case 4:
		return 2 * time.Hour
	case 5:
		return time.Hour
	}
	return 0
}

// backoffMultiplier returns 1, 2 or 4 for the backoff steps 0, 1 and 2; a larger step counts as 2.
func backoffMultiplier(step int) int64 {
	switch {
	case step <= 0:
		return 1
	case step == 1:
		return 2
	default:
		return 4
	}
}

// InitiativeDue returns the nominal time of the next initiative slot of in: the base interval of its X05 level,
// multiplied by the backoff step and counted from LastSlotAt or, before the first slot, from AnchorAt. ok is false when
// the level is off or neither time is known. The Planner and Messenger both call it, so they agree on the nominal time.
func InitiativeDue(in Intent) (time.Time, bool) {
	interval := initiativeInterval(in.X05)
	if interval == 0 {
		return time.Time{}, false
	}
	base := in.LastSlotAt
	if base.IsZero() {
		base = in.AnchorAt
	}
	if base.IsZero() {
		return time.Time{}, false
	}
	return canonicalTime(base).Add(interval * time.Duration(backoffMultiplier(in.BackoffStep))), true
}

// canonicalTime rounds down to the precision shared by both services and PostgreSQL.
func canonicalTime(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

// KnownKind reports whether kind is one of the closed set of schedule kinds.
func KnownKind(kind string) bool {
	switch kind {
	case KindAssignment, KindCommission, KindOwnerMessagePlan, KindReactionWatch, KindFeedback, KindLoopReaction, KindInitiative, KindNoticeRetry, KindReminder:
		return true
	}
	return false
}

// PlanIDPrefix returns the prefix that every PlanID of kind starts with: "v1:", the kind and a colon.
func PlanIDPrefix(kind string) string { return "v1:" + kind + ":" }
