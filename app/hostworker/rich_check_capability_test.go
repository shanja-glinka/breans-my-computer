package hostworker

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// The host announces that it serves the check of the look of a message only when its tool server factory can start the check-only listener,
// so the Orchestrator hands the policy of the check to it and the policy "none" to an older host (IMPL-078 debt); the marker is no capability.
func TestProbeAnnouncesTheCheckOnlyWithAFactoryThatServesIt(t *testing.T) {
	t.Parallel()
	announced := func(w *Worker) bool {
		info := w.Probe(context.Background())
		if len(info) != 1 {
			t.Fatalf("inventory %+v", info)
		}
		var features []string
		if err := json.Unmarshal(info[0].Capabilities, &features); err != nil {
			t.Fatalf("capabilities: %v", err)
		}
		return slices.Contains(features, producttools.RichCheckFeature)
	}
	with := newWorkFixture(t)
	with.w.cfg.ToolServers = richCheckFactory{}
	if !announced(with.w) {
		t.Error("a host whose factory serves the check does not announce it")
	}
	without := newWorkFixture(t)
	without.w.cfg.ToolServers = nil
	if announced(without.w) {
		t.Error("a host with no tool server factory announces the check")
	}
	if orch.ValidCapabilityName(producttools.RichCheckFeature) {
		t.Error("the marker is grantable")
	}
}

// richCheckFactory is a tool server factory that offers the check-only mode.
type richCheckFactory struct{}

func (richCheckFactory) Start(context.Context, func(context.Context, producttools.Call) (producttools.Result, error)) (ports.ToolSession, error) {
	return nil, nil
}

func (richCheckFactory) StartRichCheck(context.Context) (ports.ToolSession, error) { return nil, nil }
