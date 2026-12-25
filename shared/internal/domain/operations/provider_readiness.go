package operations

import (
	"slices"
	"time"
)

// IsGeneralWindow reports whether the window is one of the general windows that keep a principal out
// when used up (D-92 item 9, B12 clarification): Claude's five_hour and seven_day, Codex's primary and
// secondary window of the main bucket. A model-specific window (seven_day_opus), credits and extra
// usage never exclude. The web panel uses the identical set.
func (w CheckWindow) IsGeneralWindow() bool {
	switch w.ID {
	case "five_hour", "seven_day", "codex/primary", "codex/secondary":
		return true
	}
	return false
}

// ExhaustionInForce reports whether the balancer still keeps the principal out because of this
// check (D-92 item 9, IMPL-059 B12). The Orchestrator stores the exclusion deadline with the check, and
// that deadline is the answer: an exhausted check is in force while now is before ExcludedUntil
// (B12b). The windows are not consulted when it is present, because the published window list is
// cut and the window that holds the exclusion may be the one cut. Only a check without a deadline
// (an Orchestrator that does not send it yet) falls back to the window rule: the latest reset of the
// used-up general windows, and a used-up check whose windows give no reset leaves the stale verdict
// (fifteen minutes) as the only limit. The web panel applies the same rule (`exhaustionInForce`).
func (c PrincipalCheck) ExhaustionInForce(now time.Time) bool {
	if c.Status != CheckExhausted {
		return false
	}
	if c.ExcludedUntil != nil {
		return now.Before(*c.ExcludedUntil)
	}
	var latest *time.Time
	for _, window := range c.Windows {
		if !window.IsGeneralWindow() || window.UsedPercent < 100 || window.ResetsAt == nil {
			continue
		}
		if latest == nil || window.ResetsAt.After(*latest) {
			latest = window.ResetsAt
		}
	}
	return latest == nil || now.Before(*latest)
}

// Current returns the check readiness may rely on: one that exists and is not stale. A stale check
// says nothing about the login today, so it refines nothing ("no data is neither health nor refusal").
func (p ServerWorkerPrincipal) Current() *PrincipalCheck {
	if p.Check == nil || p.Check.Stale {
		return nil
	}
	return p.Check
}

// Ready reports whether the subscription can take work as far as the server worker list shows:
// its worker is enabled and online, the subscription is active with a saved login, and its current
// check neither says the login is gone or expired nor that the provider's limit is used up. The
// worker must also allow the provider (an empty list allows every one). The host, route and group
// axes belong to the snapshot and are not repeated here.
func (p ServerWorkerPrincipal) Ready(worker ServerWorker, now time.Time) bool {
	if !worker.Enabled || !worker.Online || p.State != "active" || p.LoginRequired() {
		return false
	}
	// A worker able to relay a personal key has no platform subscription of its own.
	if p.AuthMode == "api_key" && !p.CredentialSaved {
		return false
	}
	if len(worker.AllowedProviders) > 0 && !slices.Contains(worker.AllowedProviders, p.Provider) {
		return false
	}
	check := p.Current()
	if check == nil {
		return true
	}
	switch check.Status {
	case CheckNoLogin, CheckExpired:
		return false
	case CheckExhausted:
		return !check.ExhaustionInForce(now)
	}
	return true
}

// ProviderReady reports whether some subscription of the provider on the listed workers is ready.
func ProviderReady(workers []ServerWorker, provider string, now time.Time) bool {
	for _, worker := range workers {
		for _, p := range worker.Principals {
			if p.Provider == provider && p.Ready(worker, now) {
				return true
			}
		}
	}
	return false
}
