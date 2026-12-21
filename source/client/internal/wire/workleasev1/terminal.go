package workleasev1

import (
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// WriteIntent is the durable fact recorded before native spawn or write.
type WriteIntent struct {
	InputID          string    `json:"inputId"`
	OperationID      string    `json:"operationId"`
	WriterGeneration int64     `json:"writerGeneration"`
	Deadline         time.Time `json:"deadline"`
	Digest           string    `json:"digest"`
}

func (w WriteIntent) valid() bool {
	return ValidIDs(w.InputID, w.OperationID) && w.WriterGeneration > 0 && ValidTime(w.Deadline) && ValidDigest(w.Digest)
}

// NoSendProof names the committed fence proving the input never reached CLI.
type NoSendProof struct {
	Kind               string     `json:"kind"`
	BrokerInstance     string     `json:"brokerInstance"`
	WriterGeneration   int64      `json:"writerGeneration"`
	Digest             string     `json:"digest"`
	Scope              *WorkScope `json:"scope,omitempty"`
	ExecutionRequestID string     `json:"executionRequestId,omitempty"`
	OperationID        string     `json:"operationId,omitempty"`
}

func (p NoSendProof) valid() bool {
	if !ValidIDs(p.BrokerInstance) || p.WriterGeneration < 1 || !ValidDigest(p.Digest) {
		return false
	}
	if p.Scope != nil || p.ExecutionRequestID != "" || p.OperationID != "" {
		if p.Scope == nil || !p.Scope.Valid() || !ValidIDs(p.ExecutionRequestID, p.OperationID) {
			return false
		}
	}
	return p.Kind == "no_send" || p.Kind == "not_written"
}

// Usage is an observed provider turn delta when known. Unknown usage carries
// no token counters and never represents a zero-cost turn.
type Usage struct {
	Known        bool   `json:"known"`
	SeriesID     string `json:"seriesId,omitempty"`
	InputTokens  *int64 `json:"inputTokens,omitempty"`
	OutputTokens *int64 `json:"outputTokens,omitempty"`
	CachedTokens *int64 `json:"cachedTokens,omitempty"`
}

func (u Usage) valid() bool {
	if !u.Known {
		return u.SeriesID == "" && u.InputTokens == nil && u.OutputTokens == nil && u.CachedTokens == nil
	}
	return ValidIDs(u.SeriesID) && u.InputTokens != nil && u.OutputTokens != nil && u.CachedTokens != nil &&
		*u.InputTokens >= 0 && *u.OutputTokens >= 0 && *u.CachedTokens >= 0
}

// EndState describes physical completion independently of action visibility.
type EndState string

const (
	// Completed requires the independently recorded semantic action.
	Completed EndState = "completed"
	// NoFinalAction means the model returned without a required final action.
	NoFinalAction EndState = "no_final_action"
	// NotStarted requires positive proof of no send.
	NotStarted EndState = "not_started"
	// Stopped confirms termination of the started turn.
	Stopped EndState = "stopped"
	// TimedOut confirms termination after the deadline.
	TimedOut EndState = "timed_out"
	// Failed reports a known provider failure.
	Failed EndState = "failed"
	// OutcomeUnknown records a possible write or run with no verified outcome.
	OutcomeUnknown EndState = "outcome_unknown"
)

// LocalTerminalV1 carries physical completion and usage. Its final fields
// can refer to an existing semantic action, with no text or output payload.
type LocalTerminalV1 struct {
	wire.Header
	ExecutionRequestID string       `json:"executionRequestId"`
	NativeTurnID       string       `json:"nativeTurnId,omitempty"`
	ReportRevision     int64        `json:"reportRevision"`
	EndState           EndState     `json:"endState"`
	FinalActionKey     *ActionKey   `json:"finalActionKey,omitempty"`
	FinalDigest        string       `json:"finalDigest,omitempty"`
	ObservedUsage      *Usage       `json:"observedUsage"`
	NoSendProof        *NoSendProof `json:"noSendProof,omitempty"`
	// ProviderLimitUntil is the reset of the login that the provider CLI gave when it ended the turn at the limit of the login,
	// in RFC 3339, or empty when the turn ended at no limit (IMPL-084 D-192). The host sets it with the receipt provider_limit.
	ProviderLimitUntil string `json:"providerLimitUntil,omitempty"`
}

// Validate binds terminal facts to an attempt and requires typed no-send evidence.
func (r LocalTerminalV1) Validate() error {
	if !ValidIDs(r.ExecutionRequestID) || r.ReportRevision < 1 || (r.NativeTurnID != "" && !ValidIDs(r.NativeTurnID)) ||
		r.ObservedUsage == nil || !r.ObservedUsage.valid() || (r.FinalActionKey == nil) != (r.FinalDigest == "") ||
		(r.ProviderLimitUntil != "" && !validLimitUntil(r.ProviderLimitUntil)) {
		return ErrInvalid
	}
	if r.FinalActionKey != nil && (!r.FinalActionKey.Valid() || !ValidDigest(r.FinalDigest) ||
		r.FinalActionKey.ExecutionRequestID != r.ExecutionRequestID || r.FinalActionKey.NativeTurnID != r.NativeTurnID) {
		return ErrInvalid
	}
	switch r.EndState {
	case NotStarted:
		if r.NoSendProof != nil && r.NoSendProof.Kind == "no_send" && r.NoSendProof.valid() &&
			(r.NoSendProof.ExecutionRequestID == "" || r.NoSendProof.ExecutionRequestID == r.ExecutionRequestID) &&
			r.NativeTurnID == "" && r.FinalActionKey == nil && !r.ObservedUsage.Known {
			return nil
		}
	case Completed:
		if r.FinalActionKey != nil && r.NoSendProof == nil {
			return nil
		}
	case NoFinalAction:
		if ValidIDs(r.NativeTurnID) && r.FinalActionKey == nil && r.NoSendProof == nil {
			return nil
		}
	case Stopped, TimedOut, Failed, OutcomeUnknown:
		if r.NoSendProof == nil {
			return nil
		}
	}
	return ErrInvalid
}

// validLimitUntil reports whether s is the time of a provider limit's reset in RFC 3339.
func validLimitUntil(s string) bool {
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}
