package orchestration

import "errors"

// ReceiptKind is the kind of a host receipt.
type ReceiptKind string

// Receipt kinds of the host protocol (§5.4).
const (
	ReceiptPrepared    ReceiptKind = "prepared"
	ReceiptDispatching ReceiptKind = "dispatching"
	ReceiptDelivered   ReceiptKind = "delivered"
	ReceiptProgress    ReceiptKind = "progress"
	ReceiptUsage       ReceiptKind = "usage"
	ReceiptResult      ReceiptKind = "result"
	ReceiptError       ReceiptKind = "error"
	ReceiptCancelled   ReceiptKind = "cancelled"
	ReceiptNoSend      ReceiptKind = "no_send"
)

// ErrUnknownReceipt rejects a receipt kind outside the protocol.
var ErrUnknownReceipt = errors.New("unknown receipt kind")

// Valid reports whether k belongs to the protocol.
func (k ReceiptKind) Valid() bool {
	switch k {
	case ReceiptPrepared, ReceiptDispatching, ReceiptDelivered, ReceiptProgress, ReceiptUsage,
		ReceiptResult, ReceiptError, ReceiptCancelled, ReceiptNoSend:
		return true
	}
	return false
}

// UsageScope says how a usage figure relates to earlier ones: a delta of this
// turn, a cumulative figure of the whole native session, or an estimate. A
// cumulative Claude total is never turned into a delta (UA-09).
type UsageScope string

// Usage scopes.
const (
	UsageTurnDelta         UsageScope = "turn_delta"
	UsageCumulativeSession UsageScope = "cumulative_session"
	UsageEstimate          UsageScope = "estimate"
)

// Usage is the provider-reported consumption of one attempt. Complete is
// false when the provider did not report every figure.
type Usage struct {
	// IncludesImageGeneration keeps measured tokens without applying a text-only price to an image SKU.
	IncludesImageGeneration bool       `json:"includesImageGeneration,omitempty"`
	Scope                   UsageScope `json:"scope"`
	SeriesID                string     `json:"seriesId,omitempty"`
	Model                   string     `json:"model,omitempty"`
	InputTokens             int64      `json:"inputTokens"`
	OutputTokens            int64      `json:"outputTokens"`
	// CachedTokens are cache reads, named as Core's tariff reads them.
	CachedTokens int64 `json:"cachedInputTokens,omitempty"`
	// CacheWriteTokens are cache writes; Claude splits them into 5m and 1h.
	CacheWriteTokens   int64 `json:"cacheWriteInputTokens,omitempty"`
	CacheWrite5mTokens int64 `json:"cacheWrite5mTokens,omitempty"`
	CacheWrite1hTokens int64 `json:"cacheWrite1hTokens,omitempty"`
	CostMicroUSD       int64 `json:"costMicroUsd,omitempty"`
	// PeakRequestInputTokens is the largest prompt (fresh, cached and cache-write input tokens) of one provider request of
	// the turn. It is absent when the CLI reports usage only for the whole turn, which both supported CLIs do today, so no
	// adapter fills it; the price equivalent of a model with a long-context surcharge is then a floor.
	PeakRequestInputTokens int64 `json:"peakRequestInputTokens,omitempty"`
	// ContextTokens is the size of the context at the last call of the turn to the model, as the CLI reports it (IMPL-072 A2): for Claude the input,
	// cache read and cache write tokens of its last assistant message; for Codex the input tokens, cached part included, of the last response of the
	// turn, read from its rollout (its stdout reports only the sum over the calls of the turn). Zero when the CLI reported nothing; it is no price input.
	ContextTokens int64 `json:"contextTokens,omitempty"`
	// ContextOutputTokens are the output tokens of the call ContextTokens measured, the answer that the measured input does not hold yet (IMPL-072
	// A2): filled by Codex from its rollout; zero when unknown, and then the work core takes OutputTokens of the turn. It is no price input.
	ContextOutputTokens int64 `json:"contextOutputTokens,omitempty"`
	Complete            bool  `json:"complete"`
	Synthetic           bool  `json:"synthetic,omitempty"`
}

// Units is the provider-reservation charge of u in the group's units:
// fresh input, cache writes and output (cache reads are not charged).
func (u Usage) Units() int64 { return u.InputTokens + u.CacheWriteTokens + u.OutputTokens }

// Receipt is one idempotent host report, keyed by (attempt, kind, seq).
type Receipt struct {
	AttemptID string
	Kind      ReceiptKind
	Seq       int
	Fence     int64
	Body      []byte
	// Trace is the W3C traceparent of the attempt's request, the parent of the observation of this receipt; empty when none (IMPL-083 F20).
	Trace string
}

// ReceiptDecision says what to do with a stored receipt: Apply changes the
// job only when the fence is current; Settle is true for usage whatever the
// fence, because a late authentic usage is still reconciled once (MSA-A07).
type ReceiptDecision struct {
	Apply  bool
	Settle bool
}

// Decide classifies a receipt. authentic means its fence is the attempt's
// own fence; latest means the attempt is the job's newest one. Only an
// authentic receipt of the latest attempt changes the job; authentic usage
// of any attempt is settled once. A superseded attempt never applies.
func Decide(kind ReceiptKind, authentic, latest bool) ReceiptDecision {
	return ReceiptDecision{Apply: authentic && latest, Settle: authentic && kind == ReceiptUsage}
}
