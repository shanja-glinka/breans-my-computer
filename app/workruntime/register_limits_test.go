package workruntime

import (
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// frozenLimits are limits of the policy that Core froze, as the work holds them once the answer to its first registration
// was stored (workbridge.WithServiceLimitsSink): different from the defaults of the domain in every field.
func frozenLimits() work.Limits {
	return work.Limits{
		InboxTurnsPerHour: 5, ReconsiderMinMs: 30_000, ReconsiderMaxMs: 7_200_000, ProviderDeferralMs: 600_000,
		CooperatorTurnsPerHour: 7, AmbientTurnsPerHour: 3, NoProgressTurns: 2, ContinuesPerItem: 11, AnswerWindowMs: 900_000,
		SessionBudgetTokens: 200_000, SessionPressurePercent: 80,
	}
}

// TestFirstRegistrationTakesNoLimitsFromTheAssembly (10E-0, K120, Assignment): the assembly answer names the policy configured at
// that moment, which Core may change before it freezes the policy of the work, so the host takes the limits of a work from
// the answer to its registration and the first registration carries the domain defaults.
func TestFirstRegistrationTakesNoLimitsFromTheAssembly(t *testing.T) {
	resp := developmentAssembly()
	resp.Service = serviceAnswerFixture()
	uc, r, _, _, _ := assemblyRig(t, resp)
	registerService(t, uc, r, "register-1", "asm-1")
	l := r.st.states[testWorkID].Work.Limits
	if l.InboxTurnsPerHour != 0 || l.ReconsiderMinMs != 0 || l.ReconsiderMaxMs != 0 || l.ContinuesPerItem != 0 || l.ProviderDeferralMs != 0 ||
		l.CooperatorTurnsPerHour != 0 || l.NoProgressTurns != 0 || l.AmbientTurnsPerHour != 0 || l.AnswerWindowMs != 0 {
		t.Fatalf("limits = %+v, want the domain defaults (zero)", l)
	}
}

// TestReregistrationRepeatsTheStoredLimits (K120, K97): a new revision of a registered work carries the limits its state
// holds, the ones of the answer to its first registration, so the new revision does not take them away.
func TestReregistrationRepeatsTheStoredLimits(t *testing.T) {
	first := developmentAssembly()
	first.Service = serviceAnswerFixture()
	uc, r, src, _, _ := assemblyRig(t, first)
	registerService(t, uc, r, "register-1", "asm-1")
	// The answer to the first registration was stored by the bridge.
	st := r.st.states[testWorkID]
	st.Work.Limits.InboxTurnsPerHour, st.Work.Limits.ReconsiderMinMs, st.Work.Limits.ReconsiderMaxMs, st.Work.Limits.ContinuesPerItem = 5, 30_000, 7_200_000, 11
	st.Work.Limits.ProviderDeferralMs, st.Work.Limits.CooperatorTurnsPerHour, st.Work.Limits.NoProgressTurns = 600_000, 7, 2
	st.Work.Limits.AmbientTurnsPerHour, st.Work.Limits.AnswerWindowMs = 3, 900_000
	// The settings of the session of a task the owner set (IMPL-072, D-148) stay with a new revision as well.
	st.Work.Limits.SessionBudgetTokens, st.Work.Limits.SessionPressurePercent = 200_000, 80
	// The settings of single participants as well (review of 17 November): the entry of a participant the revision no longer has stays and is not
	// applied, as before; Core answers a later registration with coop = 0 only, so a lost entry would never come back.
	participants := []work.SessionSetting{{ParticipantID: "p-gone", BudgetTokens: 64_000}, {ParticipantID: work.CooperatorID, PressurePercent: 60}}
	st.Work.Limits.SessionParticipants = participants
	r.st.states[testWorkID] = st

	second := secondRevision()
	second.Service = serviceAnswerFixture()
	src.mu.Lock()
	src.resp = second
	src.mu.Unlock()
	registerService(t, uc, r, "register-2", "asm-2")

	w := r.st.states[testWorkID].Work
	want := frozenLimits()
	want.MaxParallelPerParticipant, want.MaxAttempts, want.MaxReviewRounds = DefaultMaxParallelPerParticipant, DefaultMaxAttempts, second.MaxReviewRounds
	want.SessionParticipants = participants
	if w.ConfigRevision != "asm-2" || !reflect.DeepEqual(w.Limits, want) {
		t.Fatalf("work %q limits = %+v, want the stored %+v", w.ConfigRevision, w.Limits, want)
	}
}
