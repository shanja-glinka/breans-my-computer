package hostworker

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
)

func TestProbeAnnouncesObserveOnlyChatRestriction(t *testing.T) {
	t.Parallel()
	info := newWorkFixture(t).w.Probe(t.Context())
	if len(info) != 1 {
		t.Fatalf("inventory %+v", info)
	}
	var features []string
	if err := json.Unmarshal(info[0].Capabilities, &features); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(features, producttools.ObserveOnlyFeature) {
		t.Fatalf("features %v, want %s", features, producttools.ObserveOnlyFeature)
	}
}
