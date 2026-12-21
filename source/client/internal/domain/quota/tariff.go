package quota

import (
	"encoding/json"
	"math/big"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
)

// TariffVersion identifies the source-reviewed standard token equivalence table.
const TariffVersion = "weighted-2026-09-27"

// Usage contains disjoint per-turn categories; costUsd is deliberately ignored.
type Usage struct {
	// IncludesImageGeneration keeps measured tokens without applying a text-only price to an image SKU.
	IncludesImageGeneration bool   `json:"includesImageGeneration,omitempty"`
	InputTokens             *int64 `json:"inputTokens"`
	OutputTokens            *int64 `json:"outputTokens"`
	CachedInputTokens       int64  `json:"cachedInputTokens"`
	CacheWriteInputTokens   int64  `json:"cacheWriteInputTokens"`
	CacheWrite5mTokens      int64  `json:"cacheWrite5mTokens"`
	CacheWrite1hTokens      int64  `json:"cacheWrite1hTokens"`
	Complete                bool   `json:"complete"`
	Synthetic               bool   `json:"synthetic"`
	LongContext             bool   `json:"longContext"`
	// PeakRequestInputTokens is the largest prompt (fresh, cached and cache-write input tokens) of one provider request of
	// the turn; nil when the provider did not report usage per request. Only [Equivalent] reads it.
	PeakRequestInputTokens *int64 `json:"peakRequestInputTokens"`
}

// Measure converts complete actual telemetry into microcredits, rounding up once.
// Rates are standard USD/MTok multiplied by 10000; the result is an internal
// equivalence, not an invoice. Sources: developers.openai.com/api/docs/pricing
// and platform.claude.com/docs/en/about-claude/pricing, checked 2026-09-27.
func Measure(executor, model string, raw json.RawMessage) (int64, bool) {
	var u Usage
	if json.Unmarshal(raw, &u) != nil {
		return 0, false
	}
	return measure(executor, model, u)
}

// measure is [Measure] over parsed usage.
func measure(executor, model string, u Usage) (int64, bool) {
	if !u.Complete || u.Synthetic || u.IncludesImageGeneration || u.InputTokens == nil || u.OutputTokens == nil {
		return 0, false
	}
	entry, ok := models.Known(model)
	if !ok || entry.Tariff.Standard == (models.TokenRates{}) {
		return 0, false
	}
	r := entry.Tariff.Standard
	if u.LongContext && entry.Tariff.Threshold > 0 {
		r = entry.Tariff.Long
	}
	if u.LongContext && executor == "codex" {
		r.Input *= 2
		r.Read *= 2
		r.Write *= 2
		r.Output = r.Output * 3 / 2
	}
	input := *u.InputTokens
	write := u.CacheWriteInputTokens
	if executor == "codex" {
		input -= u.CachedInputTokens
		input -= write
	}
	if executor == "claude" {
		write = u.CacheWrite5mTokens
		if u.CacheWriteInputTokens != write+u.CacheWrite1hTokens {
			return 0, false
		}
	}
	values := []int64{input, u.CachedInputTokens, write, u.CacheWrite1hTokens, *u.OutputTokens}
	weights := []int64{r.Input, r.Read, r.Write, r.Write1h, r.Output}
	total := new(big.Int)
	for i, v := range values {
		if v < 0 {
			return 0, false
		}
		total.Add(total, new(big.Int).Mul(big.NewInt(v), big.NewInt(weights[i])))
	}
	// One credit equals 1000 base input tokens, so divide scaled rates by ten.
	total.Add(total, big.NewInt(9))
	total.Div(total, big.NewInt(10))
	if !total.IsInt64() {
		return 0, false
	}
	return total.Int64(), true
}

// EquivalentState says how far the sum of [Equivalent] can be trusted.
type EquivalentState string

// States of [Equivalent].
const (
	// EquivalentNone: no sum, the usage cannot be priced (model without a price, usage incomplete or synthetic).
	EquivalentNone EquivalentState = "none"
	// EquivalentExact: the sum is what [Measure] gives, and the whole turn was priced at the standard rate.
	EquivalentExact EquivalentState = "exact"
	// EquivalentFloor: the sum is at the standard rate of a model that charges more for a long context, and the turn may
	// have been priced above it, so the real equivalent is not below the sum.
	EquivalentFloor EquivalentState = "floor"
)

// longContextTier says whether the model is priced above the standard rate for a long prompt, and the largest prompt of one
// request still priced at the standard rate. A threshold of 0 means the tariff table does not record where the higher tier
// begins, so no request size can clear it. Codex models carry a surcharge for every model of the table ([Measure] raises the
// rates of the codex executor when the tier is long), but the table keeps no threshold for them.
func longContextTier(executor, model string) (surcharge bool, threshold int64) {
	if executor == "codex" {
		return true, 0
	}
	entry, _ := models.Known(model)
	return entry.Tariff.Threshold > 0, entry.Tariff.Threshold
}

// Equivalent is the price of one turn at the standard API rates in nano-USD (1e-9 USD: the unit of [Measure]), with the
// state of the sum. It is the money equivalent of the usage, not an invoice. The sum is always the standard-rate amount: for
// a model without a long-context surcharge it is exact; for a model with one it is exact only when the usage names the
// largest prompt of one request and that prompt is not above the threshold of the tier, otherwise the sum is a floor, because
// the usage of the whole turn does not say how much of it fell into the higher tier. A usage that cannot be priced is 0 and
// [EquivalentNone]. For [EquivalentExact] the sum equals [Measure] of the same usage.
func Equivalent(executor, model string, raw json.RawMessage) (nanoUSD int64, state EquivalentState) {
	var u Usage
	if json.Unmarshal(raw, &u) != nil {
		return 0, EquivalentNone
	}
	longTier := u.LongContext
	u.LongContext = false
	nano, ok := measure(executor, model, u)
	if !ok {
		return 0, EquivalentNone
	}
	surcharge, threshold := longContextTier(executor, model)
	if !surcharge {
		return nano, EquivalentExact
	}
	if !longTier && threshold > 0 && u.PeakRequestInputTokens != nil && *u.PeakRequestInputTokens >= 0 && *u.PeakRequestInputTokens <= threshold {
		return nano, EquivalentExact
	}
	return nano, EquivalentFloor
}

// TariffModel returns the model whose tariff settles an entry reserved for
// reserved. A reported model replaces the reserved one only when the
// reservation named a Claude alias (sonnet, opus[1m], haiku) and the report
// is a concrete model of the same family, so an executor can never choose a
// cheaper tariff than the one reserved.
func TariffModel(reserved, reported string) string {
	return models.TariffModel(reserved, reported)
}
