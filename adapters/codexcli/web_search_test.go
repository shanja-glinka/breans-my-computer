package codexcli

import (
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestCatalogueTurnFollowsTheHostSearchPermission pins IMPL-083 phase 3 final review F11: a product-catalogue Codex turn gets
// live hosted search only with the host's permission and has it off otherwise; other turns are not touched.
func TestCatalogueTurnFollowsTheHostSearchPermission(t *testing.T) {
	t.Parallel()
	catalogue := ports.Turn{Tools: "product-read-v1", MCPAddress: "http://127.0.0.1:1/mcp"}
	if got := argsWith(catalogue, "", nil, nil, true); !slices.Contains(got, `web_search="live"`) || slices.Contains(got, `web_search="disabled"`) {
		t.Fatalf("permitted catalogue turn: %q", got)
	}
	if got := argsWith(catalogue, "", nil, nil, false); !slices.Contains(got, `web_search="disabled"`) || slices.Contains(got, `web_search="live"`) {
		t.Fatalf("catalogue turn without the permission: %q", got)
	}
	for _, s := range argsWith(ports.Turn{}, "", nil, nil, true) {
		if s == `web_search="live"` || s == `web_search="disabled"` {
			t.Fatalf("a non-catalogue turn got a search setting: %q", s)
		}
	}
}
