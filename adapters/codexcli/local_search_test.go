package codexcli

import (
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestLocalWorkUsesLiveSearchAlongsideAssistantActions(t *testing.T) {
	turn := ports.Turn{Tools: "none", AssistantMCPAddress: "http://127.0.0.1:8080/mcp", AssistantTools: []string{"say"}}
	if args := Args(turn, "schema", nil); !slices.Contains(args, `web_search="live"`) {
		t.Fatal("local search not live")
	}
	turn.AssistantMCPAddress = ""
	turn.AssistantTools = nil
	if slices.Contains(Args(turn, "schema", nil), `web_search="live"`) {
		t.Fatal("unrelated task gained search")
	}
}
