package hostworker

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// A host with a protected live session announces the write fence with the input markers of IMPL-083 phase 5, and a host without the protected
// session announces none of them (R2-ORCH-06). The strict order of the inputs travels with the write fence (IMPL-084 phase 4-ORD).
func TestProbeAnnouncesTheWriteFenceWithTheProtectedSession(t *testing.T) {
	t.Parallel()
	for _, protected := range []bool{false, true} {
		f := newWorkFixture(t)
		f.exec.version = clisupport.CodexFrom
		f.w.cfg.AssistantLoop = true
		f.w.cfg.AssistantWriteFence = func(string) bool { return protected }
		info := f.w.Probe(t.Context())
		if len(info) != 1 {
			t.Fatalf("inventory %+v", info)
		}
		var features []string
		if err := json.Unmarshal(info[0].Capabilities, &features); err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(features, loopv1.CapabilityWriteFence); got != protected {
			t.Fatalf("protected %v: features %v, write fence announced = %v", protected, features, got)
		}
		if got := slices.Contains(features, loopv1.CapabilityGroupThoughts); got != protected {
			t.Fatalf("protected %v: features %v, group thoughts announced = %v", protected, features, got)
		}
	}
}
