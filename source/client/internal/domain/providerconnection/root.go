package providerconnection

import (
	"math"
	"time"
)

// RootOperation is immutable origin authority. It records no balances or spend;
// family consumption comes exclusively from existing quota ledger entries.
type RootOperation struct {
	ID, PayerID, RequesterID, Origin, ContainerID, TriggerID, TriggerDigest string
	TriggerRevision, VisibilityEpoch                                        int64
	FundingPlanID                                                           string
	FundingRevision                                                         int64
	Bounds                                                                  Bounds
	CreatedAt                                                               time.Time
}

// AddFamilyBounds conservatively aggregates independent planned dimensions.
// Actual measured credits are supplied separately by the ledger owner; unknown
// outcomes keep their full allocation rather than becoming zero.
func AddFamilyBounds(total, next Bounds) (Bounds, error) {
	if total.Currency != "" && (next.MoneyMicrounits == nil || next.Currency != total.Currency) {
		return total, ErrDenied
	}
	for _, pair := range [][2]*int64{{&total.Microcredits, &next.Microcredits}, {&total.InputTokens, &next.InputTokens}, {&total.OutputTokens, &next.OutputTokens}, {&total.DurationMS, &next.DurationMS}, {&total.MaxInputBytes, &next.MaxInputBytes}} {
		if *pair[1] < 0 || *pair[0] > math.MaxInt64-*pair[1] {
			return total, ErrInvalid
		}
		*pair[0] += *pair[1]
	}
	if total.MoneyMicrounits != nil {
		if next.MoneyMicrounits == nil || *next.MoneyMicrounits < 0 || *total.MoneyMicrounits > math.MaxInt64-*next.MoneyMicrounits {
			return total, ErrDenied
		}
		money := *total.MoneyMicrounits + *next.MoneyMicrounits
		total.MoneyMicrounits = &money
	}
	return total, nil
}

// FitsFamilyBounds compares independent units without conversion or rollup
// charging. A configured monetary bound refuses unknown monetary coverage.
func FitsFamilyBounds(total, limit Bounds) bool {
	return total.Microcredits <= limit.Microcredits && total.InputTokens <= limit.InputTokens && total.OutputTokens <= limit.OutputTokens && total.DurationMS <= limit.DurationMS && total.MaxInputBytes <= limit.MaxInputBytes && (limit.MoneyMicrounits == nil || total.MoneyMicrounits != nil && total.Currency == limit.Currency && *total.MoneyMicrounits <= *limit.MoneyMicrounits)
}
