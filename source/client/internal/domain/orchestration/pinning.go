package orchestration

import (
	"strconv"
	"time"
)

// PersonalBindingSeparator joins a session key and the personal host of a
// personal route; the binding of that route is a separate row (D-92 item 8).
const PersonalBindingSeparator = "@"

// MaxSessionEpochBytes bounds the opaque epoch a submission may carry.
const MaxSessionEpochBytes = 128

// MaxSessionBindingKeys bounds one session binding availability read.
const MaxSessionBindingKeys = 200

// PausedCredentialGrace bounds how long a paused principal without a credential
// (a cli_login awaiting its credential) keeps its worker waiting, counted from its
// last state change. After it the worker has no login and a pinned turn is lost
// (D-92 item 4). Draining (a credential activation) is never bounded: it waits.
const PausedCredentialGrace = 30 * time.Minute

// ReasonWorkerUnavailable is the failure code of a job whose pinned worker
// can no longer serve its session (D-92 item 4). It is a safe code for users.
const ReasonWorkerUnavailable = "worker_unavailable"

// Availability reasons of a pinned worker, as the session binding read reports
// them. worker_offline also covers a worker whose only logins are transient
// (a credential activation or a pause): the turn waits for them.
const (
	ReasonWorkerDeleted      = "worker_deleted"
	ReasonWorkerOffline      = "worker_offline"
	ReasonProviderNotAllowed = "provider_not_allowed"
	ReasonNoLogin            = "no_login"
)

// BindingKey is the key of the session binding row a job uses. A job of a
// personal route keys its row by "<session>@<personal host>", so the platform
// worker session of the same agent session keeps its own row and pin (D-92 item 8).
// Without a session key, or without a personal host, the key is the session key.
func BindingKey(sessionKey, personalHostID string) string {
	if sessionKey == "" || personalHostID == "" {
		return sessionKey
	}
	return sessionKey + PersonalBindingSeparator + personalHostID
}

// EpochStep is what a turn's epoch does to the stored epoch of its session (D-92 item 3).
type EpochStep int

// Epoch steps.
const (
	// EpochKeep leaves the session as it is: the turn carries no epoch, the
	// epoch is the stored one, or the turn's epoch is older than the stored one.
	EpochKeep EpochStep = iota
	// EpochAdopt stores the first epoch of a session whose stored epoch is empty;
	// the pin and the native handle stay.
	EpochAdopt
	// EpochNewer starts a new session: the pin and the native handle go, and the
	// stored epoch becomes the turn's epoch.
	EpochNewer
)

// ParseSessionEpoch reads an epoch of the form "<behavior version>.<worker epoch>",
// two non-negative decimal integers. ok is false for any other value, which
// Submission.Validate refuses at intake.
func ParseSessionEpoch(epoch string) (behavior, worker uint64, ok bool) {
	var major, minor string
	var found bool
	for i := range len(epoch) {
		if epoch[i] == '.' {
			major, minor, found = epoch[:i], epoch[i+1:], true
			break
		}
	}
	if !found {
		return 0, 0, false
	}
	behavior, errA := strconv.ParseUint(major, 10, 64)
	worker, errB := strconv.ParseUint(minor, 10, 64)
	if errA != nil || errB != nil {
		return 0, 0, false
	}
	return behavior, worker, true
}

// EpochStepOf decides what incoming does to stored (D-92 item 3). Epochs compare
// numerically, component by component, so 1.10 is newer than 1.9. An incoming
// epoch that is not the same as, or newer than, the stored one keeps the session
// as it is. Submission.Validate refuses any other format, so only validated
// epochs reach this function; an unparsable one keeps the session.
func EpochStepOf(stored, incoming string) EpochStep {
	switch {
	case incoming == "" || incoming == stored:
		return EpochKeep
	case stored == "":
		return EpochAdopt
	}
	sb, sw, sok := ParseSessionEpoch(stored)
	ib, iw, iok := ParseSessionEpoch(incoming)
	if !sok || !iok || ib < sb || ib == sb && iw <= sw {
		return EpochKeep // older or the same epoch, or not a valid epoch
	}
	return EpochNewer
}

// CarriesWorkerReset reports whether epoch names an applied worker reset: its
// worker component is above zero (D-92 item 3: applying an update to an agent whose
// worker is unavailable raises it). A binding of an older release stores no epoch;
// such an epoch is still taken as a newer one there, whatever the standing of the
// pinned worker, so the applied reset is never lost. An epoch with worker
// component zero is not a reset: it is adopted, and a lost pin keeps failing the turn.
func CarriesWorkerReset(epoch string) bool {
	_, worker, ok := ParseSessionEpoch(epoch)
	return ok && worker > 0
}

// HostStanding is what admission needs to know about a worker a session is
// pinned to, read in one statement. The groups judged are the scheduled allowance
// groups that serve the job's executor (judgeWorker; the availability read takes
// its provider as the executor, the same way), so a login of any of them keeps the
// worker; no such group is no login. A login is a principal in state active or
// draining, or paused with a credential, or paused without one for at most
// PausedCredentialGrace from its last state change (D-92 item 4).
type HostStanding struct {
	Found           bool
	State           string
	Enabled         bool
	Deleted         bool
	Seen            bool
	ProviderAllowed bool
	// HasLogin reports a login of a serving group (see the type comment). Without
	// one the worker has no login (no_login).
	HasLogin bool
	// Active reports a credentialed principal of a serving group in state active:
	// one that can take a turn now. A login that is not active makes the worker
	// offline: the turn waits.
	Active bool
	// Revoked reports a personal machine revoked from its owner: definitively lost.
	Revoked bool
}

// Lost reports whether the pinned worker is definitively unusable for the job:
// missing, deleted, revoked, disabled, not allowed for the provider, or without
// any login of the serving groups (see HostStanding). Only such a job fails at once
// (D-92 item 4); silence, a draining login and a bounded paused login wait.
func (h HostStanding) Lost() bool {
	return !h.Found || h.Deleted || h.Revoked || !h.Enabled || h.State == "disabled" || !h.ProviderAllowed || !h.HasLogin
}

// Offline reports whether the pinned worker can take no turn now but is not
// lost: not seen within the host TTL, not in the active state, or with a login
// only in a transient state. The job waits; it never moves.
func (h HostStanding) Offline() bool { return !h.Seen || h.State != "active" || !h.Active }

// AvailabilityReason explains why a pinned worker cannot serve its session, or
// returns the empty reason when it can. The order matches admission: definitive
// causes (deleted, revoked, disabled, provider, no login) come before the
// transient one. A revoked personal machine reads as deleted: it is detached
// from its owner and cannot take the session again.
func (h HostStanding) AvailabilityReason() string {
	switch {
	case !h.Found || h.Deleted || h.Revoked:
		return ReasonWorkerDeleted
	case !h.Enabled || h.State == "disabled":
		return ReasonWorkerDisabled
	case !h.ProviderAllowed:
		return ReasonProviderNotAllowed
	case !h.HasLogin:
		return ReasonNoLogin
	case h.Offline():
		return ReasonWorkerOffline
	}
	return ""
}

// AvailabilityQuery names one session of an availability read: its binding key
// and the provider its next turn runs under. An empty provider reads the worker only.
type AvailabilityQuery struct {
	Key      string
	Provider string
}

// BindingAvailability is the availability of one session key: the worker it is
// pinned to and whether that worker can take its next turn. A key that is not
// pinned is available, because the balancer places it at its next activation.
type BindingAvailability struct {
	Key          string
	PinnedHostID string
	Available    bool
	Reason       string
	// SessionEpoch is the epoch stored in the binding; empty for a key without one.
	SessionEpoch string
}

// AvailabilityOf builds the answer for one key from its pin, the epoch stored
// in its binding and the worker standing.
func AvailabilityOf(key, pinnedHostID, sessionEpoch string, standing HostStanding) BindingAvailability {
	if pinnedHostID == "" {
		return BindingAvailability{Key: key, Available: true, SessionEpoch: sessionEpoch}
	}
	reason := standing.AvailabilityReason()
	return BindingAvailability{Key: key, PinnedHostID: pinnedHostID, Available: reason == "", Reason: reason, SessionEpoch: sessionEpoch}
}

// validSessionEpoch reports whether epoch has the form "<behavior version>.<worker epoch>".
func validSessionEpoch(epoch string) bool {
	_, _, ok := ParseSessionEpoch(epoch)
	return ok
}
