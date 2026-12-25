package hostworker

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// Review R4-01: the host announces that it reads the context of a session start apart from the task, so the Orchestrator sends it
// apart only to such a host; the marker is no capability a grant or a role can name.
func TestProbeAnnouncesThatTheStartContextIsReadApart(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	info := f.w.Probe(context.Background())
	if len(info) != 1 {
		t.Fatalf("inventory %+v", info)
	}
	var features []string
	if err := json.Unmarshal(info[0].Capabilities, &features); err != nil {
		t.Fatalf("capabilities: %v", err)
	}
	if !slices.Contains(features, ws1.CapabilityStartContextV1) {
		t.Fatalf("features %v, want %s", features, ws1.CapabilityStartContextV1)
	}
	if orch.ValidCapabilityName(ws1.CapabilityStartContextV1) {
		t.Fatal("the marker is not grantable")
	}
}
