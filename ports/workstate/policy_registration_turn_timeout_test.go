package workstate

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestPolicyChangeKeepsTheTurnTimeoutOutOfTheWorkCore (IMPL-071): a policy change without a turn timeout stores as it did,
// one with it stores and compares by it, and applying a change never gives the work core a limit it does not enforce.
func TestPolicyChangeKeepsTheTurnTimeoutOutOfTheWorkCore(t *testing.T) {
	plain := ServicePolicyChange{PreviousRevision: "r1", PreviousPolicyDigest: "sha256:x", CooperatorTurnsPerHour: 60, AmbientTurnsPerHour: 3}
	raw, err := json.Marshal(plain)
	if err != nil || strings.Contains(string(raw), "urnTimeout") {
		t.Fatalf("a change without a turn timeout stores as %s (%v)", raw, err)
	}
	set := plain
	set.TurnTimeoutMs = 600_000
	raw, err = json.Marshal(set)
	if err != nil || !strings.HasSuffix(string(raw), `"turnTimeoutMs":600000}`) {
		t.Fatalf("a change with a turn timeout stores as %s (%v)", raw, err)
	}
	var back ServicePolicyChange
	if err := json.Unmarshal(raw, &back); err != nil || !reflect.DeepEqual(back, set) || reflect.DeepEqual(back, plain) {
		t.Fatalf("a stored change reads back and compares by the turn timeout: %+v (%v)", back, err)
	}

	for name, c := range map[string]struct {
		change   ServicePolicyChange
		negative bool
	}{
		"plain":    {plain, false},
		"set":      {set, false},
		"reset":    {ServicePolicyChange{CooperatorTurnsPerHour: 60, ResetTurnTimeout: true}, false},
		"negative": {ServicePolicyChange{CooperatorTurnsPerHour: 60, TurnTimeoutMs: -1}, true},
	} {
		if c.change.Negative() != c.negative {
			t.Errorf("%s: Negative = %v", name, !c.negative)
		}
	}
	before := work.Limits{MaxAttempts: 3, AnswerWindowMs: 5}
	if got := set.Apply(before); got.CooperatorTurnsPerHour != 60 || got.AmbientTurnsPerHour != 3 || got.AnswerWindowMs != 5 || got.MaxAttempts != 3 {
		t.Fatalf("Apply = %+v", got)
	}
}
