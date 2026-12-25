package workruntime

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// TestWorkOfAssemblyMapsTheTakeoverRole: the take-over role of an assembly role becomes the policy of the role of the work (IMPL-071,
// D-138), and a role without one keeps none.
func TestWorkOfAssemblyMapsTheTakeoverRole(t *testing.T) {
	asm := workbridgev1.AssemblyResponse{Roles: []workbridgev1.AssemblyRole{
		{Key: "implement", ReviewBy: "review", TakeoverBy: "senior"},
		{Key: "senior", ReviewBy: "review"},
		{Key: "review"},
	}}
	w, _, err := workOfAssembly(asm, RegisterAssemblyRequest{})
	if err != nil {
		t.Fatalf("workOfAssembly: %v", err)
	}
	want := map[string]string{"implement": "senior", "senior": "", "review": ""}
	if len(w.Roles) != len(want) {
		t.Fatalf("roles = %+v", w.Roles)
	}
	for _, r := range w.Roles {
		if want[r.Key] != r.TakeoverBy {
			t.Fatalf("role %q takes over %q, want %q", r.Key, r.TakeoverBy, want[r.Key])
		}
	}
}

// delegateJSON encodes a delegate action with the given parts.
func delegateJSON(t *testing.T, parts []map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"action": "delegate", "parts": parts})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestDelegateActionReadsAfterItemsWithinSixteen: a part reads the ids of existing tasks it follows next to the numbers of its
// own action (IMPL-071, F8), the two together are bounded by MaxAfter, and one more is refused.
func TestDelegateActionReadsAfterItemsWithinSixteen(t *testing.T) {
	parts := make([]map[string]any, 10)
	for i := range parts {
		parts[i] = map[string]any{"goal": fmt.Sprintf("part %d", i), "assigneeId": "", "role": "member"}
	}
	parts[9]["after"] = []int{0, 1, 2, 3, 4, 5, 6, 7}
	parts[9]["afterItems"] = []string{"e1", "e2", "e3", "e4", "e5", "e6", "e7", "e8"}
	act, err := parseAction(delegateJSON(t, parts))
	if err != nil {
		t.Fatalf("sixteen after parts: %v", err)
	}
	if got := act.Parts[9].AfterItems; !reflect.DeepEqual(got, []string{"e1", "e2", "e3", "e4", "e5", "e6", "e7", "e8"}) {
		t.Fatalf("afterItems = %v", got)
	}
	parts[9]["after"] = []int{0, 1, 2, 3, 4, 5, 6, 7, 8}
	if _, err := parseAction(delegateJSON(t, parts)); !errors.Is(err, errActionOutput) {
		t.Fatalf("seventeen after parts: err = %v, want an invalid action", err)
	}
}
