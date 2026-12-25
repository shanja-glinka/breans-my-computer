package hostworker

import (
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// TestWorkCoreAnnouncesTheStagesWhileItIsLive: the live work core announces work_stages_v2 exactly where it announces the tools of
// the roles (IMPL-071, D-138), and a core that is not live announces neither.
func TestWorkCoreAnnouncesTheStagesWhileItIsLive(t *testing.T) {
	live := &Worker{}
	live.cfg.WorkCore = func() WorkCoreState { return WorkCoreState{Enabled: true, Live: true} }
	got := live.withWorkCore(nil)
	if !slices.Contains(got, workbridgev1.CapabilityWorkStagesV2) || !slices.Contains(got, workbridgev1.CapabilityWorkRoleToolsV1) || !slices.Contains(got, workbridgev1.CapabilityWorkRetryV1) {
		t.Fatalf("a live core announces %v, want the stages and the tools of the roles", got)
	}
	idle := &Worker{}
	idle.cfg.WorkCore = func() WorkCoreState { return WorkCoreState{Enabled: true, Live: false} }
	if slices.Contains(idle.withWorkCore(nil), workbridgev1.CapabilityWorkStagesV2) {
		t.Fatal("a core that is not live announces the stages")
	}
}
