package providerconnection

import (
	"strconv"
	"strings"
)

// Availability reasons of a session's pinned worker, as Orchestrator answers
// them (IMPL-059 B3, D-92 item 4 and item 11). They are domain values: the wire
// contract of the availability read maps to them in the adapters. An empty
// reason means the session is available.
const (
	// AvailabilityDisabled: the platform administrator disabled the worker.
	AvailabilityDisabled = "worker_disabled"
	// AvailabilityDeleted: the worker was removed from the registry.
	AvailabilityDeleted = "worker_deleted"
	// AvailabilityOffline: the worker is not visible right now; the session waits.
	AvailabilityOffline = "worker_offline"
	// AvailabilityNoLogin: the worker has no working login for the provider.
	AvailabilityNoLogin = "no_login"
	// AvailabilityProviderNotAllowed: the worker does not allow the provider.
	AvailabilityProviderNotAllowed = "provider_not_allowed"
)

// WorkerAvailability is Orchestrator's answer for one session: the worker it is
// pinned to (empty before its first activation), whether that worker can run
// it now, and the reason when it cannot.
type WorkerAvailability struct {
	PinnedHostID string
	Available    bool
	Reason       string
	// SessionEpoch is the epoch stored in the session's binding; empty when it
	// has none. A reset that applied an update to the agent has reached the
	// binding only once it equals the epoch the agent would send now.
	SessionEpoch string
}

// WorkerBlocked reports whether a session whose pinned worker answered with
// available and reason cannot run there until the agent is updated (IMPL-059
// B3, D-89, D-92 item 3): the worker is disabled or deleted, has no login for the
// provider, or does not allow the provider. An available session and a
// temporarily invisible worker (worker_offline) are not blocked.
func WorkerBlocked(available bool, reason string) bool {
	if available {
		return false
	}
	switch reason {
	case AvailabilityDisabled, AvailabilityDeleted, AvailabilityNoLogin, AvailabilityProviderNotAllowed:
		return true
	}
	return false
}

// BlockedSessions returns the binding keys of answers whose worker cannot run
// the session (see [WorkerBlocked]) and whose binding carries the epoch the
// session would send now (current maps a key to that epoch, see [SessionEpoch]).
// A binding with another epoch has not met the session's present epoch: either
// an applied reset has not reached it yet, or it is older than the session
// itself, so the session is not offered as unavailable and a repeat apply
// changes nothing. It is the one derivation of the blocked sessions that the
// update list and the apply of Core and Messenger share; the reads that produce
// the answers stay with each application.
//
// A pinned binding of an older release stores no epoch. It meets a session
// whose worker epoch is still zero (no reset applied), so a lost legacy pin is
// offered; once a reset is applied (worker epoch above zero) it waits like any
// other for the turn that carries the new epoch to reach Orchestrator.
func BlockedSessions(answers map[string]WorkerAvailability, current map[string]string) map[string]bool {
	out := make(map[string]bool)
	for key, a := range answers {
		if WorkerBlocked(a.Available, a.Reason) && epochMet(a.SessionEpoch, current[key]) {
			out[key] = true
		}
	}
	return out
}

// epochMet reports whether a binding storing stored has met a session that
// sends current: the same epoch, or an empty stored epoch of a session with no
// applied reset ("<version>.0").
func epochMet(stored, current string) bool {
	return stored == current || stored == "" && strings.HasSuffix(current, ".0")
}

// SessionEpoch is the session epoch sent with a session key: "<behavior
// version>.<worker epoch>" (contract B3). Applying an update to an agent whose
// worker is unavailable raises the worker epoch, and Orchestrator then drops
// the pin and the native session.
func SessionEpoch(behaviorVersion, workerEpoch int64) string {
	return strconv.FormatInt(behaviorVersion, 10) + "." + strconv.FormatInt(workerEpoch, 10)
}
