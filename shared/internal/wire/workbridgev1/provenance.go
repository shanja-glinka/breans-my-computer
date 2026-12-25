package workbridgev1

import (
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// JournalRef adds immutable provenance beside the legacy journal event.
// Persist it by (journalEpoch, seq) without changing the old event bytes, digest or execution ID.
type JournalRef struct {
	WorkID        string   `json:"workId"`
	JournalEpoch  int64    `json:"journalEpoch"`
	Seq           int64    `json:"seq"`
	EventDigest   string   `json:"eventDigest"`
	SourceEventID string   `json:"sourceEventId"`
	TurnRef       *TurnRef `json:"turnRef,omitempty"`
	Trace         string   `json:"trace,omitempty"`
}

// Valid checks the immutable journal key and its optional W3 turn correlation.
func (r JournalRef) Valid() bool {
	return r.JournalEpoch > 0 && r.Seq > 0 && workleasev1.ValidIDs(r.WorkID, r.SourceEventID) &&
		workleasev1.ValidDigest(r.EventDigest) && (r.Trace == "" || ValidTrace(r.Trace)) &&
		(r.TurnRef == nil || (r.TurnRef.Valid() && r.TurnRef.WorkID == r.WorkID &&
			workleasev1.ValidIDs(r.TurnRef.ExecutionRequestID)))
}

// ValidTrace checks the bounded W3C version-00 traceparent form used by recorded inputs.
func ValidTrace(value string) bool {
	if len(value) != 55 || value[:3] != "00-" || value[35] != '-' || value[52] != '-' {
		return false
	}
	trace, span, flags := value[3:35], value[36:52], value[53:]
	return strings.Trim(trace, "0") != "" && strings.Trim(span, "0") != "" &&
		isLowerHex(trace) && isLowerHex(span) && isLowerHex(flags)
}

func isLowerHex(value string) bool {
	return strings.IndexFunc(value, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	}) == -1
}
