package loopv1

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Operations that the write barrier decides before one piece of an input reaches the agent (IMPL-083 phase 1c §2).
const (
	// WriteThreadStart opens a new provider thread for a session.
	WriteThreadStart = "thread_start"
	// WriteThreadResume resumes a thread the server kept with the same bootstrap.
	WriteThreadResume = "thread_resume"
	// WriteTurnStart starts a turn that carries an input.
	WriteTurnStart = "turn_start"
	// WriteTurnSteer adds an input to a running turn.
	WriteTurnSteer = "turn_steer"
	// WriteBasisCheck asks whether an input's basis is still current before the host marks the input given. It reserves no window,
	// writes no journal entry and carries no Outcome, so the host may ask before the input reaches the agent (IMPL-084 phase 1b-A, F11).
	WriteBasisCheck = "basis_check"
)

// ReasonStaleBasis is the refusal reason when the basis of a write or of a basis check is no longer current.
const ReasonStaleBasis = "stale_basis"

// ReasonPriorRetired confirms that a missing predecessor no longer orders this input. It never grants a write.
const ReasonPriorRetired = "prior_retired"

// ErrPriorRetired signals an authenticated order check for an obsolete predecessor.
var ErrPriorRetired = errors.New(ReasonPriorRetired)

// ErrInputWithdrawn signals a previously withdrawn command, even when cleanup beat its inbox delivery.
var ErrInputWithdrawn = errors.New("input withdrawn")

// Outcomes of one write, reported by its completion call (IMPL-083 phase 1c §2). They are three distinct values: a zero write
// (WriteNotWritten) is proven before the first byte, a full write (WriteWritten) is proven after the last one, and an unknown write
// (WriteUnknown) may be partial and is never treated as either.
const (
	// WriteNotWritten is a zero write: none of the operation's bytes reached the agent.
	WriteNotWritten = "not_written"
	// WriteWritten is a full write: every byte of the operation was written.
	WriteWritten = "written"
	// WriteUnknown is an unknown write: some bytes may have reached the agent, and the rest is not known.
	WriteUnknown = "unknown"
)

// Verdicts of the write barrier.
const (
	// MaxWriteTTLMs is the maximum write window, in milliseconds.
	MaxWriteTTLMs = 2000
	// WriteAllowed admits the write: the host may write before the TTL of the response ends.
	WriteAllowed = "allowed"
	// WriteRefused refuses the write; Reason names why, as a safe code.
	WriteRefused = "refused"
	// WriteRecorded confirms that a completion call stored its outcome.
	WriteRecorded = "recorded"
	// WriteCurrent confirms that a basis check found the input's basis current; it grants no window and carries no TTL.
	WriteCurrent = "current"
)

// ValidWriteOperation reports whether op is one of the operations of the write barrier.
func ValidWriteOperation(op string) bool {
	switch op {
	case WriteThreadStart, WriteThreadResume, WriteTurnStart, WriteTurnSteer, WriteBasisCheck:
		return true
	}
	return false
}

// ValidWriteOutcome reports whether outcome is one of the three distinct outcomes of a write.
func ValidWriteOutcome(outcome string) bool {
	switch outcome {
	case WriteNotWritten, WriteWritten, WriteUnknown:
		return true
	}
	return false
}

// WriteRequest asks the write barrier for permission to write one operation of an input (IMPL-083 phase 1c §2). The same endpoint records
// the completion of that write: the completion repeats the request with Outcome set, and the identifiers and the write number stay as
// they were. An admission retry with the same body can return only the remainder of
// the original deadline, and only while unconsumed and unexpired. A completed key
// replays as recorded with its stored outcome, and an expired or otherwise
// closed key without a stored outcome is refused. A matching completion replays
// the same stored outcome, and a different admission body or outcome conflicts.
type WriteRequest struct {
	wire.Header
	// SessionID is the session key the host received in [InputArgs.SessionKey].
	SessionID string `json:"sessionId"`
	// CommandID is the input's command id (the Messenger task id).
	CommandID string `json:"commandId"`
	// HostCommandID is the host command that delivers the input to the session.
	HostCommandID string `json:"hostCommandId"`
	// Fence is the host's fence of the command; a stale fence is refused.
	Fence int64 `json:"fence"`
	// Basis is the generations the write relies on, with explicit zeros.
	Basis *Basis `json:"basis"`
	// ManifestDigest is the digest of the frozen manifest the write uses.
	ManifestDigest string `json:"manifestDigest"`
	// Operation is one of the Write operations of this package.
	Operation string `json:"operation"`
	// WriteNo numbers the writes of one command; a repeat of an operation takes a new number only after a proven WriteNotWritten.
	WriteNo int64 `json:"writeNo"`
	// Nonce is the host's unique token for this write, kept with the command before any byte is written.
	Nonce string `json:"nonce"`
	// Outcome is empty on the admission call and one of WriteNotWritten, WriteWritten or WriteUnknown on the completion call.
	Outcome string `json:"outcome,omitempty"`
	// MissingPrior asks only whether this exact predecessor of the stored handout still applies.
	MissingPrior string `json:"missingPrior,omitempty"`
	// HandoutDeadline bounds an admission on the signed Orchestrator-to-Messenger hop.
	// Orchestrator derives it from storage. It is not part of the host's write identity.
	HandoutDeadline *time.Time `json:"handoutDeadline,omitempty"`
}

// UnmarshalJSON distinguishes omitted Outcome (admission) from invalid null or empty outcomes.
func (r *WriteRequest) UnmarshalJSON(raw []byte) error {
	type request WriteRequest
	var value request
	fields := struct {
		*request
		Outcome json.RawMessage `json:"outcome"`
	}{request: &value}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields.Outcome != nil {
		if err := json.Unmarshal(fields.Outcome, &value.Outcome); err != nil || !ValidWriteOutcome(value.Outcome) {
			return ErrInvalid
		}
	}
	if value.Basis == nil {
		return ErrInvalid
	}
	*r = WriteRequest(value)
	return nil
}

// Validate reports ErrInvalid when a field is missing or outside its bound, or when Outcome is set to a value that is not one of
// the three outcomes, or when a basis check carries an Outcome.
func (r WriteRequest) Validate() error {
	if r.SessionID == "" || r.CommandID == "" || r.HostCommandID == "" || r.ManifestDigest == "" || r.Nonce == "" ||
		r.Fence < 1 || r.WriteNo < 1 || !ValidWriteOperation(r.Operation) || r.Basis == nil || r.Basis.Validate() != nil {
		return ErrInvalid
	}
	if r.Outcome != "" && !ValidWriteOutcome(r.Outcome) {
		return ErrInvalid
	}
	if r.MissingPrior != "" && (r.Operation != WriteBasisCheck || len(r.MissingPrior) > 128) {
		return ErrInvalid
	}
	if r.Operation == WriteBasisCheck && r.Outcome != "" {
		return ErrInvalid
	}
	return nil
}

// WriteResponse is the barrier's answer to a [WriteRequest]. A refused admission carries Reason; TTLMs is the time the host may spend
// on the write from the moment it asked, never longer than the input's own delivery bound.
type WriteResponse struct {
	wire.Header
	// Verdict is WriteAllowed, WriteRefused, WriteRecorded or, for a basis check, WriteCurrent.
	Verdict string `json:"verdict"`
	// Reason is a safe code when the verdict is WriteRefused, for example stale_basis, expired or conflict.
	Reason string `json:"reason,omitempty"`
	// WriteNo echoes the request's write number.
	WriteNo int64 `json:"writeNo"`
	// Nonce echoes the request's nonce.
	Nonce string `json:"nonce"`
	// TTLMs is the remaining write time in milliseconds; zero for a refusal or a recorded completion.
	TTLMs int64 `json:"ttlMs"`
	// Outcome is the recorded write result, including on an admission replay after completion.
	Outcome string `json:"outcome,omitempty"`
}

// UnmarshalJSON requires an explicit TTL and rejects an empty or null outcome.
func (s *WriteResponse) UnmarshalJSON(raw []byte) error {
	type response WriteResponse
	var value response
	fields := struct {
		*response
		TTLMs   *int64          `json:"ttlMs"`
		Outcome json.RawMessage `json:"outcome"`
	}{response: &value}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields.TTLMs == nil {
		return ErrInvalid
	}
	if fields.Outcome != nil {
		if err := json.Unmarshal(fields.Outcome, &value.Outcome); err != nil || !ValidWriteOutcome(value.Outcome) {
			return ErrInvalid
		}
	}
	value.TTLMs = *fields.TTLMs
	*s = WriteResponse(value)
	return nil
}

// ValidateFor checks the echoed write identity and the verdict allowed for the
// request. Even a matching allowed reply permits I/O only once, before the
// deadline measured from the start of the request, and after the host durably
// records consumption. The input's delivery deadline still bounds the write.
func (s WriteResponse) ValidateFor(r WriteRequest) error {
	if r.Validate() != nil || s.WriteNo != r.WriteNo || s.Nonce != r.Nonce {
		return ErrInvalid
	}
	switch s.Verdict {
	case WriteAllowed:
		if r.Operation != WriteBasisCheck && r.Outcome == "" && s.Outcome == "" && s.Reason == "" && s.TTLMs > 0 && s.TTLMs <= MaxWriteTTLMs {
			return nil
		}
	case WriteRefused:
		if s.Reason != "" && s.TTLMs == 0 && s.Outcome == "" {
			return nil
		}
	case WriteRecorded:
		if r.Operation != WriteBasisCheck && s.Reason == "" && s.TTLMs == 0 && ValidWriteOutcome(s.Outcome) && (r.Outcome == "" || r.Outcome == s.Outcome) {
			return nil
		}
	case WriteCurrent:
		if r.Operation == WriteBasisCheck && s.Reason == "" && s.TTLMs == 0 && s.Outcome == "" {
			return nil
		}
	}
	return ErrInvalid
}
