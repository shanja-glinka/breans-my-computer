package discussionv1

import (
	"encoding/json"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

const (
	// Succeeded records an on-time successful CLI terminal.
	Succeeded = "succeeded"
	// Timeout records the authoritative deadline outcome.
	Timeout = "timeout"
	// Failed records an unsuccessful run.
	Failed = "failed"
	// Cancelled records cancellation of an outstanding run.
	Cancelled = "cancelled"
	// Applied records committed reduction in Core.
	Applied = "applied"
	// IgnoredStale records a known terminal received after the product attempt closed.
	IgnoredStale = "ignored_stale"
	// RunLost is the legacy outcome of success without a transport result.
	RunLost = "run_lost"
)

// Result carries the exact D-40 parser input as bounded bytes.
// An empty Output within a present result retains the existing invalid/correction path.
type Result struct {
	Output            []byte `json:"output,omitempty"`
	CandidateConflict bool   `json:"candidateConflict,omitempty"`
}

// TerminalBody is the canonical relay body signed by Orchestrator after its durable decision.
type TerminalBody struct {
	wire.Header
	Issuer         string        `json:"issuer"`
	Execution      Execution     `json:"execution"`
	Fence          *orchv1.Fence `json:"fence,omitempty"`
	ReceiptVersion int64         `json:"receiptVersion"`
	Outcome        string        `json:"outcome"`
	Cause          string        `json:"cause,omitempty"`
	CompletedAt    time.Time     `json:"completedAt"`
	Trace          string        `json:"trace,omitempty"`
	Result         *Result       `json:"result,omitempty"`
	// RawText, Usage and Model are the runner's report of the turn, as a loop result carries them (IMPL-084 phase 4-D). Core stores them on the
	// execution. An empty member is what the runner did not report; an absent member keeps the digest of an older terminal.
	RawText string          `json:"rawText,omitempty"`
	Usage   json.RawMessage `json:"usage,omitempty"`
	Model   string          `json:"model,omitempty"`
	// WebChecked is the host's observation of a search or page read, outside the model's candidate.
	WebChecked bool `json:"webChecked,omitempty"`
}

// Terminal is the versioned, byte-identifiable Orchestrator result.
type Terminal struct {
	TerminalBody
	Digest string `json:"digest"`
}

// Validate checks timed success, scope, result bounds and canonical digest.
func (r Terminal) Validate() error {
	if r.V != wire.Version || r.Issuer != wire.ServiceOrchestrator || !r.Execution.Valid() ||
		r.ReceiptVersion < 1 || !workleasev1.ValidTime(r.CompletedAt) ||
		(r.Fence != nil && !fenceMatches(r.Execution, *r.Fence)) ||
		(r.Cause != "" && !workleasev1.ValidIDs(r.Cause)) || (r.Trace != "" && !workbridgev1.ValidTrace(r.Trace)) ||
		(r.Usage != nil && !json.Valid(r.Usage)) {
		return workleasev1.ErrInvalid
	}
	switch r.Outcome {
	case Succeeded:
		if r.Fence == nil || !r.CompletedAt.Before(r.Execution.DeadlineAt) ||
			(r.Result != nil && (len(r.Result.Output) > MaxOutputBytes || (r.Result.CandidateConflict && len(r.Result.Output) != 0))) {
			return workleasev1.ErrInvalid
		}
	case Timeout, Failed, Cancelled:
		if r.Result != nil || r.Cause == "" {
			return workleasev1.ErrInvalid
		}
	default:
		return workleasev1.ErrInvalid
	}
	digest, err := workleasev1.DigestOf(r.TerminalBody)
	if err != nil || digest != r.Digest {
		return workleasev1.ErrInvalid
	}
	return nil
}

// MissingTransportResult identifies the historical succeeded-plus-nil result case.
func (r Terminal) MissingTransportResult() bool {
	return r.Outcome == Succeeded && r.Result == nil
}

// TerminalAck consumes the exact terminal only after Core commits its outcome or stale receipt.
type TerminalAck struct {
	wire.Header
	Issuer         string `json:"issuer"`
	RunID          string `json:"runId"`
	AttemptID      string `json:"attemptId"`
	ReceiptVersion int64  `json:"receiptVersion"`
	Digest         string `json:"digest"`
	Disposition    string `json:"disposition"`
}

// Validate checks the immutable acknowledgment key and recorded Core outcome.
func (a TerminalAck) Validate() error {
	if a.Issuer != wire.ServiceCore || !workleasev1.ValidIDs(a.RunID, a.AttemptID) ||
		a.ReceiptVersion < 1 || !workleasev1.ValidDigest(a.Digest) ||
		(a.Disposition != Applied && a.Disposition != IgnoredStale) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// Matches checks that neither a different attempt nor a different terminal version consumes the relay.
func (a TerminalAck) Matches(r Terminal) bool {
	return a.V == wire.Version && a.Validate() == nil && r.Validate() == nil && a.RunID == r.Execution.RunID &&
		a.AttemptID == r.Execution.AttemptID && a.ReceiptVersion == r.ReceiptVersion && a.Digest == r.Digest
}
