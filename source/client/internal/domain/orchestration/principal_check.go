package orchestration

import (
	"errors"
	"math"
	"regexp"
	"time"
)

// The login and limit check of a principal (IMPL-059 B12, D-92 item 9). Each host checks the
// principals it owns and reports the raw outcome; the Orchestrator keeps the latest check of every
// principal, decides exhaustion by one rule of its own (H3), and the balancer skips a principal
// whose current login is known to be unusable for a while.

// Check statuses. A host reports [CheckValid], [CheckNoLogin], [CheckExpired] or [CheckError];
// [CheckExhausted] is decided here from the raw windows and never by the host.
const (
	CheckValid     = "valid"
	CheckNoLogin   = "no_login"
	CheckExpired   = "expired"
	CheckExhausted = "exhausted"
	CheckError     = "error"
)

// Bounds of the check protocol (L3, H2).
const (
	// MaxCheckPrincipals is how many principals one report carries.
	MaxCheckPrincipals = 8
	// MaxCheckWindows is how many windows a check of one principal carries.
	MaxCheckWindows = 8
	// CheckExcludeFor is how long a principal whose login is unusable, or whose limit is
	// exhausted without a nearer reset, stays out of the balancer's choice; it is also the age
	// after which a check no longer counts as current (the panel's stale rule).
	CheckExcludeFor = 15 * time.Minute
	// CheckMaxAge is the age of a check at receipt beyond which it is dropped: a report that
	// waited that long in a retry says nothing about now.
	CheckMaxAge = 10 * time.Minute
	// CheckMaxAhead is how far into the future a host's checkedAt may be, measured against the
	// Orchestrator's clock at receipt; a larger lead is a wrong clock and is refused.
	CheckMaxAhead = 60 * time.Second
)

// Reasons a check was not taken (the skip list of the answer and the log).
const (
	CheckSkipUnknownPrincipal = "unknown_principal"
	CheckSkipFutureClock      = "clock_ahead"
	CheckSkipTooOld           = "too_old"
	CheckSkipSuperseded       = "superseded"
	CheckSkipInvalid          = "invalid"
)

// ErrCheckFromFuture refuses a check whose time is ahead of the Orchestrator's clock by more
// than [CheckMaxAhead].
var ErrCheckFromFuture = errors.New("principal check is from the future")

// ErrCheckTooOld drops a check that is older than [CheckMaxAge] when it arrives.
var ErrCheckTooOld = errors.New("principal check is too old")

// CheckWindow is one raw limit window of a provider.
type CheckWindow struct {
	ID            string
	UsedPercent   float64
	ResetsAt      *time.Time
	WindowMinutes *int
}

// PrincipalCheck is one check as a host reported it.
type PrincipalCheck struct {
	PrincipalID       string
	CredentialVersion string
	Status            string
	Code              string
	CheckedAt         time.Time
	Windows           []CheckWindow
	WindowsTruncated  bool
}

// CheckVerdict is what the Orchestrator stores of an accepted check. ExcludeUntil is the zero
// time for a check that excludes nothing; ValidAt is set when the provider answered, whatever the
// windows said. ResetsAt is set only for an exhausted principal: the latest reset of its exhausted
// shared windows, which may be far beyond ExcludeUntil (the exclusion is capped at
// [CheckExcludeFor] so that the next check is looked at, but the limit lasts until the reset).
type CheckVerdict struct {
	Status            string
	Code              string
	CredentialVersion string
	Windows           []CheckWindow
	WindowsTruncated  bool
	CheckedAt         time.Time
	ReceivedAt        time.Time
	ExcludeUntil      time.Time
	ResetsAt          time.Time
	ValidAt           time.Time
}

// CheckSkip names a check that was not taken.
type CheckSkip struct {
	PrincipalID string
	Reason      string
}

// CheckReceipt is the answer to one report: the principals whose check was stored and the others
// with the reason each was skipped.
type CheckReceipt struct {
	Accepted []string
	Skipped  []CheckSkip
}

// StoredCheck is the latest check of a principal as it is stored and read back.
type StoredCheck struct {
	PrincipalID       string
	Status            string
	Code              string
	CredentialVersion string
	Windows           []CheckWindow
	WindowsTruncated  bool
	CheckedAt         time.Time
	ReceivedAt        time.Time
	// ValidAt is the Orchestrator's time of the last check the provider answered, zero before any.
	ValidAt time.Time
	// ExcludeUntil is the balancer's exclusion deadline stored with the check, zero when the check
	// excludes nothing. A reader decides "kept out" by it, never by the windows it happens to hold:
	// the window list is cut and the window that holds the exclusion may be the one cut (B12b).
	ExcludeUntil time.Time
	// ResetsAt is the reset of an exhausted principal's used-up general windows, zero for the others;
	// it may lie far beyond ExcludeUntil.
	ResetsAt time.Time
	// Stale reports that the check is older than [CheckExcludeFor] by the Orchestrator's clock.
	Stale bool
}

var checkCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// JudgeCheck validates a check of a principal of provider, applies the clock rules of H2 against
// receivedAt (the Orchestrator's clock at receipt) and the exhaustion rule of H3, and returns what
// is to be stored. A check that fails validation returns [ErrInvalid]; one from the future,
// [ErrCheckFromFuture]; one that is too old, [ErrCheckTooOld].
func JudgeCheck(provider string, c PrincipalCheck, receivedAt time.Time) (CheckVerdict, error) {
	switch c.Status {
	case CheckValid, CheckNoLogin, CheckExpired, CheckError:
	default:
		// "exhausted" is the Orchestrator's own verdict (H3).
		return CheckVerdict{}, ErrInvalid
	}
	if c.PrincipalID == "" || len(c.CredentialVersion) > 128 || c.CheckedAt.IsZero() || (c.Code != "" && !checkCode.MatchString(c.Code)) {
		return CheckVerdict{}, ErrInvalid
	}
	windows, err := checkWindows(c.Windows)
	if err != nil {
		return CheckVerdict{}, err
	}
	if c.CheckedAt.After(receivedAt.Add(CheckMaxAhead)) {
		return CheckVerdict{}, ErrCheckFromFuture
	}
	if receivedAt.Sub(c.CheckedAt) > CheckMaxAge {
		return CheckVerdict{}, ErrCheckTooOld
	}
	v := CheckVerdict{
		Status: c.Status, Code: c.Code, CredentialVersion: c.CredentialVersion, CheckedAt: c.CheckedAt.UTC(), ReceivedAt: receivedAt.UTC(),
		Windows: []CheckWindow{},
	}
	switch c.Status {
	case CheckValid:
		v.Windows, v.WindowsTruncated, v.ValidAt = windows, c.WindowsTruncated, receivedAt.UTC()
		if until, ok := exhaustedUntil(provider, windows, receivedAt); ok {
			v.Status = CheckExhausted
			v.ExcludeUntil = minTime(receivedAt.Add(CheckExcludeFor), until).UTC()
			v.ResetsAt = until.UTC()
		}
	case CheckNoLogin, CheckExpired:
		v.ExcludeUntil = receivedAt.Add(CheckExcludeFor).UTC()
	}
	return v, nil
}

// checkWindows validates the windows of a check and copies them. A share above 100 is accepted:
// a provider past its limit is exhausted all the same (H3, "100 or more"); only a negative or
// non-finite share is malformed.
func checkWindows(in []CheckWindow) ([]CheckWindow, error) {
	if len(in) > MaxCheckWindows {
		return nil, ErrInvalid
	}
	out := make([]CheckWindow, 0, len(in))
	for _, w := range in {
		if w.ID == "" || len(w.ID) > 64 || math.IsNaN(w.UsedPercent) || math.IsInf(w.UsedPercent, 0) || w.UsedPercent < 0 {
			return nil, ErrInvalid
		}
		if w.WindowMinutes != nil && (*w.WindowMinutes < 0 || *w.WindowMinutes > 10*366*24*60) {
			return nil, ErrInvalid
		}
		out = append(out, w)
	}
	return out, nil
}

// exhaustedUntil applies the exhaustion rule (H3): the shared windows of the provider that are
// used up and reset in the future. For Claude these are five_hour and seven_day, for Codex the
// primary and secondary windows of the main bucket. Windows of single models, credits and extra
// usage never exclude a principal (a recorded limitation). It returns the latest reset among the
// exhausted windows.
func exhaustedUntil(provider string, windows []CheckWindow, now time.Time) (time.Time, bool) {
	var latest time.Time
	found := false
	for _, w := range windows {
		if !sharedWindow(provider, w.ID) || w.UsedPercent < 100 || w.ResetsAt == nil || !w.ResetsAt.After(now) {
			continue
		}
		found = true
		if w.ResetsAt.After(latest) {
			latest = *w.ResetsAt
		}
	}
	return latest, found
}

// sharedWindow reports whether a window id names a limit that covers the whole provider account.
func sharedWindow(provider, id string) bool {
	switch provider {
	case "claude":
		return id == "five_hour" || id == "seven_day"
	case "codex":
		return id == "codex/primary" || id == "codex/secondary"
	}
	return false
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// CheckSkipReason maps the refusal of one check to the reason the answer lists.
func CheckSkipReason(err error) string {
	switch {
	case errors.Is(err, ErrCheckFromFuture):
		return CheckSkipFutureClock
	case errors.Is(err, ErrCheckTooOld):
		return CheckSkipTooOld
	}
	return CheckSkipInvalid
}

// Wait reasons a check gives a job that no principal can take (M1). WaitLimitsExhausted is followed
// by ":" and the moment, in UTC (RFC 3339), at which the limit of the nearest exhausted principal
// resets.
const (
	WaitLimitsExhausted = "limits_exhausted"
	WaitLoginRequired   = "login_required"
)

// BlockedPrincipal is a principal that would have taken a job but for its check.
type BlockedPrincipal struct {
	Status       string
	ExcludeUntil time.Time
	// ResetsAt is the reset of an exhausted principal's limit; zero for the others and for a check
	// stored without it, when ExcludeUntil stands in.
	ResetsAt time.Time
}

// BlockedWait names why a job waits when every principal that could run it is held back by its
// check: limits that reset at a known time win over a missing login, because they pass by
// themselves. It returns false when no principal is held back, so the caller keeps its generic
// reason.
func BlockedWait(blocked []BlockedPrincipal) (string, bool) {
	var until time.Time
	exhausted, login := false, false
	for _, b := range blocked {
		switch b.Status {
		case CheckExhausted:
			// The moment named is when the limit resets, not when the exclusion lapses: a weekly limit
			// that resets in three days is waited for until then, whatever the cap of the exclusion.
			reset := b.ResetsAt
			if reset.IsZero() {
				reset = b.ExcludeUntil
			}
			if !exhausted || reset.Before(until) {
				until = reset
			}
			exhausted = true
		case CheckExpired, CheckNoLogin:
			login = true
		}
	}
	switch {
	case exhausted:
		return WaitLimitsExhausted + ":" + until.UTC().Format(time.RFC3339), true
	case login:
		return WaitLoginRequired, true
	}
	return "", false
}
