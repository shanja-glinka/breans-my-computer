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
