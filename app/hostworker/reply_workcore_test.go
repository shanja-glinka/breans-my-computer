package hostworker

import (
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// TestWorkCoreAnnouncesTheReplyBlockOnlyWhileItIsLiveAndNamesTheFeature (IMPL-071 P8, D-145): work_reply_v1 goes with a live core that names the
// feature, never with one that does not, and a marker already in the feature list is dropped when the core cannot take the block.
func TestWorkCoreAnnouncesTheReplyBlockOnlyWhileItIsLiveAndNamesTheFeature(t *testing.T) {
	for name, tc := range map[string]struct {
		state WorkCoreState
		want  bool
	}{
		"live and names the feature": {WorkCoreState{Enabled: true, Live: true, Reply: true}, true},
		"live without the feature":   {WorkCoreState{Enabled: true, Live: true}, false},
		"not live":                   {WorkCoreState{Enabled: true, Reply: true}, false},
	} {
		w := &Worker{}
		state := tc.state
		w.cfg.WorkCore = func() WorkCoreState { return state }
		got := w.withWorkCore([]string{workbridgev1.CapabilityWorkReplyV1})
		if slices.Contains(got, workbridgev1.CapabilityWorkReplyV1) != tc.want || strings.Count(strings.Join(got, " "), workbridgev1.CapabilityWorkReplyV1) > 1 {
			t.Errorf("%s: announces %v, want the marker %v", name, got, tc.want)
		}
	}
}
