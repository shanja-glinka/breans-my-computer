package hostworker

import (
	"slices"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

func TestWorkImageCapabilityRequiresLiveCoreAndFileDelivery(t *testing.T) {
	image := workbridgev1.CapabilityWorkImageGenerationV1
	state := WorkCoreState{Enabled: true, Live: true, Files: true, ToolTurnDir: true, ImageGeneration: true}
	w := Worker{cfg: Config{WorkCore: func() WorkCoreState { return state }, WorkFiles: &WorkFileTransfer{}}}
	check := func(features []string, want bool) {
		t.Helper()
		if got := slices.Contains(orch.AnnouncedCapabilities(w.withWorkCore(features)), image); got != want {
			t.Fatalf("image generation announced = %t, want %t", got, want)
		}
	}
	check(nil, false)
	check([]string{workParticipantMCPFeature}, true)
	state.ToolTurnDir = false
	check([]string{workParticipantMCPFeature, image}, false)
	state.ToolTurnDir = true
	state.Files = false
	check([]string{workParticipantMCPFeature}, false)
	state.Files, state.Live = true, false
	check([]string{workParticipantMCPFeature}, false)
}
