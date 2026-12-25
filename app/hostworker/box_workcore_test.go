package hostworker

import (
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// TestWorkCoreAnnouncesTheBoxWhileItIsLive: the live work core announces work_box_v1 where it announces the folder exchange (IMPL-071
// step P4), a core that is not live announces neither, and a feature list that already names the marker does not carry it twice.
func TestWorkCoreAnnouncesTheBoxWhileItIsLive(t *testing.T) {
	live := &Worker{}
	live.cfg.WorkCore = func() WorkCoreState { return WorkCoreState{Enabled: true, Live: true} }
	got := live.withWorkCore([]string{workbridgev1.CapabilityWorkBoxV1})
	if !slices.Contains(got, workbridgev1.CapabilityWorkBoxV1) || !slices.Contains(got, workbridgev1.CapabilityWorkFolderUIV1) || strings.Count(strings.Join(got, " "), workbridgev1.CapabilityWorkBoxV1) != 1 {
		t.Fatalf("a live core announces %v, want the folder exchange and the box once", got)
	}
	idle := &Worker{}
	idle.cfg.WorkCore = func() WorkCoreState { return WorkCoreState{Enabled: true, Live: false} }
	if got := idle.withWorkCore([]string{workbridgev1.CapabilityWorkBoxV1}); slices.Contains(got, workbridgev1.CapabilityWorkBoxV1) {
		t.Fatalf("a core that is not live announces the box: %v", got)
	}
}
