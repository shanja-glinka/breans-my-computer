package hostworker

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

type (
	evidenceFactory struct{ richCheckFactory }
	evidenceServer  struct{}
)

func (evidenceServer) Address() string                  { return "http://127.0.0.1:7777/mcp" }
func (evidenceServer) Token() string                    { return "attempt" }
func (evidenceServer) Close() error                     { return nil }
func (evidenceServer) Report() producttools.FactsReport { return producttools.FactsReport{} }
func (evidenceFactory) StartFacts(_ context.Context, _ func(context.Context, string) (string, string, string, error)) (ports.FactsSession, error) {
	return evidenceServer{}, nil
}

// TestFactsCapabilityRequiresBothDependencies checks admission and the model-visible web permission.
func TestFactsCapabilityRequiresBothDependencies(t *testing.T) {
	w := newWorkFixture(t).w
	w.cfg.ToolServers = evidenceFactory{}
	announced := func() bool {
		info := w.Probe(t.Context())
		var features []string
		if len(info) != 1 || json.Unmarshal(info[0].Capabilities, &features) != nil {
			t.Fatal("missing inventory")
		}
		return slices.Contains(features, producttools.FactsFeature)
	}
	env := ports.Envelope{Tools: producttools.FactsPolicy}
	if announced() {
		t.Fatal("announced without a reader")
	}
	if _, err := w.facts(t.Context(), env, &ports.Turn{}); err == nil {
		t.Fatal("accepted without a reader")
	}
	w.cfg.ReadPage = func(context.Context, string) (string, string, string, error) { return "", "", "", nil }
	if !announced() {
		t.Fatal("missing facts capability")
	}
	for _, executor := range []string{"codex", "claude", "deepseek", "gemini"} {
		env.Executor = executor
		turn := ports.Turn{}
		s, err := w.facts(t.Context(), env, &turn)
		if err != nil || s == nil || turn.Tools != env.Tools || turn.RichCheckToken != "attempt" || strings.Contains(turn.SystemPrompt, "no web search") != (executor == "gemini") {
			t.Fatalf("%s: %+v %v", executor, turn, err)
		}
	}
	for _, policy := range []string{"none", producttools.RichCheckPolicy, producttools.Catalog} {
		turn := ports.Turn{Tools: policy, SystemPrompt: "before"}
		env.Tools = policy
		if s, err := w.facts(t.Context(), env, &turn); err != nil || s != nil || turn.Tools != policy || turn.RichCheckAddress != "" || turn.SystemPrompt != "before" {
			t.Fatal("changed another policy")
		}
	}
}
