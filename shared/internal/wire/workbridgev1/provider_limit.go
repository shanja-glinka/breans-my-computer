package workbridgev1

import (
	"strings"
	"time"
)

// ReasonProviderLimit is the reason of a failed report whose run the provider CLI ended at the limit of the login of the
// owner (OQ-34): the host worker sends it as the code of its receipt, the Orchestrator keeps it as the error of the job,
// and Core answers it as the Reason of StatusFailed, unchanged. A known reset time follows it after a colon, in the
// canonical UTC form of RFC 3339 to the second ("provider_limit:2026-11-05T15:40:00Z").
//
// The limit travels as a reason of the failed status, not as a status of its own, on purpose: a local core of an older
// release reads it as the failure it always was (it spends an attempt, as before), while a status it does not know would
// make every status answer of that request an error; Core passes the code without reading it, so no side needs
// ErrHostOutdated.
const ReasonProviderLimit = "provider_limit"

// idleLimitSuffix ends the reason of a limit whose turn the host has proven idle: the provider refused its first request, so the turn changed
// nothing (IMPL-129). Core and the Orchestrator pass the reason as it is, and the local core of the same computer reads the proof and keeps
// the reason without it.
const idleLimitSuffix = ":idle"

// IdleProviderLimit returns the reason of a limit with the proof that its turn did nothing.
func IdleProviderLimit(reason string) string { return reason + idleLimitSuffix }

// SplitProviderLimit returns reason without the proof of an idle turn and whether it had one. The proof counts only behind a reason a host
// writes, the limit alone or with its time in the canonical form: any other text keeps the limit and proves nothing. Another reason is returned
// as it is.
func SplitProviderLimit(reason string) (string, bool) {
	limit, proven := strings.CutSuffix(reason, idleLimitSuffix)
	at, limited := ParseProviderLimit(limit)
	if !proven || !limited {
		return reason, false
	}
	return limit, limit == ReasonProviderLimit || !at.IsZero()
}

// ParseProviderLimit reports whether reason is ReasonProviderLimit, with or without its time, and returns the time of the
// reset when it is there in the canonical form. Any other text after the colon is no time: the limit stands and the
// reset is unknown (zero), so the work is held for the deferral of its limits.
func ParseProviderLimit(reason string) (time.Time, bool) {
	if reason == ReasonProviderLimit {
		return time.Time{}, true
	}
	at, ok := strings.CutPrefix(reason, ReasonProviderLimit+":")
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, at)
	if err != nil || t.UTC().Format(time.RFC3339) != at {
		return time.Time{}, true
	}
	return t.UTC(), true
}
