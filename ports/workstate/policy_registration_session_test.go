package workstate

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestPolicyChangeCarriesTheSessionSettings (IMPL-072, D-148): a change without the settings of the session of a task stores as it did, one with them
// stores and compares by them and gives them to the work core; zero keeps what the work has, and a negative one is refused.
func TestPolicyChangeCarriesTheSessionSettings(t *testing.T) {
	plain := ServicePolicyChange{PreviousRevision: "r1", PreviousPolicyDigest: "sha256:x", CooperatorTurnsPerHour: 60}
	raw, err := json.Marshal(plain)
	if err != nil || strings.Contains(string(raw), "session") {
		t.Fatalf("a change without the settings stores as %s (%v)", raw, err)
	}
	set := plain
	set.SessionBudgetTokens, set.SessionPressurePercent = 64_000, 60
	raw, err = json.Marshal(set)
	if err != nil || !strings.HasSuffix(string(raw), `"sessionBudgetTokens":64000,"sessionPressurePercent":60}`) {
		t.Fatalf("a change with the settings stores as %s (%v)", raw, err)
	}
	var back ServicePolicyChange
	if err := json.Unmarshal(raw, &back); err != nil || !reflect.DeepEqual(back, set) || reflect.DeepEqual(back, plain) {
		t.Fatalf("a stored change reads back and compares by the settings: %+v (%v)", back, err)
	}
	had := work.Limits{SessionBudgetTokens: 200_000, SessionPressurePercent: 80}
	if l := plain.Apply(had); l.SessionBudgetTokens != 200_000 || l.SessionPressurePercent != 80 {
		t.Fatalf("a change without the settings keeps the work's: %+v", l)
	}
	if l := set.Apply(had); l.SessionBudgetTokens != 64_000 || l.SessionPressurePercent != 60 {
		t.Fatalf("a change with the settings applies them: %+v", l)
	}
	if set.Negative() || !(ServicePolicyChange{CooperatorTurnsPerHour: 1, SessionBudgetTokens: -1}).Negative() || !(ServicePolicyChange{CooperatorTurnsPerHour: 1, SessionPressurePercent: -1}).Negative() {
		t.Fatal("Negative does not judge the settings of the session")
	}
}
