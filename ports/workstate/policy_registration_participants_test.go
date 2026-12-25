package workstate

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestPolicyChangeCarriesTheSettingsOfParticipants (IMPL-072, D-148): a change without settings of participants keeps its encoding and leaves
// the ones the work has; a list replaces them, a reset takes them away; two changes compare by the list in order, an empty list and none alike.
func TestPolicyChangeCarriesTheSettingsOfParticipants(t *testing.T) {
	had := work.Limits{SessionParticipants: []work.SessionSetting{{ParticipantID: "p-a", BudgetTokens: 20_000}}}
	plain := ServicePolicyChange{PreviousRevision: "r1", PreviousPolicyDigest: "d", CooperatorTurnsPerHour: 5}
	if raw, _ := json.Marshal(plain); strings.Contains(string(raw), "session") {
		t.Fatalf("a change without the settings changed its encoding: %s", raw)
	}
	if got := plain.Apply(had); !slices.Equal(got.SessionParticipants, had.SessionParticipants) {
		t.Fatalf("none keeps them: %+v", got)
	}
	set := plain
	set.SessionParticipants = []workbridgev1.SessionSetting{{ParticipantID: "p-b", PressurePercent: 40}}
	if got := set.Apply(had); len(got.SessionParticipants) != 1 || got.SessionParticipants[0] != (work.SessionSetting{ParticipantID: "p-b", PressurePercent: 40}) {
		t.Fatalf("a list replaces them: %+v", got)
	}
	reset := plain
	reset.ResetSessionParticipants = true
	if got := reset.Apply(had); got.SessionParticipants != nil {
		t.Fatalf("a reset takes them away: %+v", got)
	}
	var back ServicePolicyChange
	raw, _ := json.Marshal(set)
	if err := json.Unmarshal(raw, &back); err != nil || !back.Equal(set) || back.Equal(plain) || back.Equal(reset) {
		t.Fatalf("round trip %s: %+v, %v", raw, back, err)
	}
	empty := plain
	empty.SessionParticipants = []workbridgev1.SessionSetting{}
	if !empty.Equal(plain) {
		t.Fatal("an empty list and none differ")
	}
	args := workbridgev1.ConfigureLimitsArgs{
		ExpectedRevision: "r1", ExpectedPolicyDigest: "sha256:" + strings.Repeat("a", 64), CooperatorTurnsPerHour: 1, AmbientTurnsPerHour: 1,
		InboxTurnsPerHour: 1, NoProgressTurns: 1, ContinuesPerItem: 1, AnswerWindowMs: 1, ProviderDeferralMs: 1, ReconsiderMinMs: 1, ReconsiderMaxMs: 1,
		SessionParticipants: set.SessionParticipants,
	}
	if !args.Valid() || len(args.Change().SessionParticipants) != 1 {
		t.Fatalf("valid arguments with settings of participants refused: %+v", args)
	}
	for _, bad := range []func(*workbridgev1.ConfigureLimitsArgs){
		func(a *workbridgev1.ConfigureLimitsArgs) { a.ResetSessionParticipants = true },
		func(a *workbridgev1.ConfigureLimitsArgs) {
			a.SessionParticipants = []workbridgev1.SessionSetting{{BudgetTokens: 20_000}}
		},
		func(a *workbridgev1.ConfigureLimitsArgs) {
			a.SessionParticipants = []workbridgev1.SessionSetting{{ParticipantID: "p", PressurePercent: -1}}
		},
	} {
		a := args
		bad(&a)
		if a.Valid() {
			t.Fatalf("invalid arguments accepted: %+v", a)
		}
	}
}
