package claudecli_test

import (
	"slices"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
)

// TestTheFeatureMatrixKeepsTheWorkCapabilitiesAnnounced: the real feature list of the adapter plus the work folder
// capabilities a host adds after its probe must still yield exactly those capabilities. A matrix row that looks like an
// MCP capability makes the whole set malformed and hides the machine's capabilities from Core (live run of IMPL-067 B4).
func TestTheFeatureMatrixKeepsTheWorkCapabilitiesAnnounced(t *testing.T) {
	t.Parallel()
	features := append(slices.Clone(claudecli.Features()), workbridgev1.CapabilityWorkspaceRead, workbridgev1.CapabilityWorkspaceWrite)
	want := []string{workbridgev1.CapabilityWorkspaceRead, workbridgev1.CapabilityWorkspaceWrite}
	if got := orch.AnnouncedCapabilities(features); !slices.Equal(got, want) {
		t.Fatalf("announced %v, want %v", got, want)
	}
}
