package modelapi

import (
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestFactsToolIsolation checks that only a facts turn can require the page tools.
func TestFactsToolIsolation(t *testing.T) {
	for _, policy := range []string{"none", producttools.RichCheckPolicy, producttools.FactsPolicy} {
		got, err := toolEndpoints(ports.Turn{Tools: policy, RichCheckAddress: "http://127.0.0.1:7/mcp", RichCheckToken: "token"}, false)
		want := []string{"rich_check"}
		if policy == producttools.FactsPolicy {
			want = append(want, "read_page", "cite")
		}
		if err != nil || len(got) != 1 || !slices.Equal(got[0].required, want) {
			t.Fatalf("%s: %+v %v", policy, got, err)
		}
	}
	if _, err := toolEndpoints(ports.Turn{Tools: producttools.FactsPolicy, MCPAddress: "http://127.0.0.1:7/mcp"}, false); err == nil {
		t.Fatal("also allowed a product catalogue")
	}
}
