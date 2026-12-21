package orchestration

import "time"

// ProviderLimitCode is the code of a receipt for a turn that the provider CLI ended because the subscription limit of the
// login is used up (OQ-34, D-117 item 5). With a known time of the reset it is followed by a colon and that time in the
// canonical UTC form of RFC 3339 to the second: "provider_limit:2026-11-05T15:40:00Z". The code is a word of the
// platform: it never carries text of the CLI.
const ProviderLimitCode = "provider_limit"

// ProviderLimitError reports that the provider CLI refused a turn at the limit of the login, recognized by the adapter of
// that CLI from the structured events of its own output, never guessed from an unknown text. ResetAt is the time the CLI
// gave for the end of the limit, zero when it gave none that could be read. Err is the failure of the CLI itself, kept
// for the operator log; its Safe class still names the executor.
type ProviderLimitError struct {
	ResetAt time.Time
	Err     error
}

// Error returns the failure of the CLI with the limit named first.
func (e *ProviderLimitError) Error() string {
	if e.Err == nil {
		return "provider limit reached"
	}
	return "provider limit reached: " + e.Err.Error()
}

// Unwrap returns the failure of the CLI.
func (e *ProviderLimitError) Unwrap() error { return e.Err }

// Code returns the receipt code of the limit: ProviderLimitCode, with the time of the reset when it is known.
func (e *ProviderLimitError) Code() string {
	if e.ResetAt.IsZero() {
		return ProviderLimitCode
	}
	return ProviderLimitCode + ":" + e.ResetAt.UTC().Truncate(time.Second).Format(time.RFC3339)
}

// maxResetUnix is the end of the times of a reset that are believed, the start of 2100: a later or a non-positive value
// is a wrong one, and the limit is then kept without a time (the work core holds it to its own deferral and bound).
const maxResetUnix = 4_102_444_800

// ResetFromUnix returns the time of a reset given in seconds since the epoch, or zero when the value is not a plausible
// time. A time already past is still returned: the work core, which has the clock, treats it as no time.
func ResetFromUnix(seconds float64) time.Time {
	if !(seconds > 0 && seconds <= maxResetUnix) {
		return time.Time{}
	}
	return time.Unix(int64(seconds), 0).UTC()
}
