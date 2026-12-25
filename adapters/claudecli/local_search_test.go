package claudecli

import (
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestLocalWorkEnablesOnlySearchAlongsideAssistantActions(t *testing.T) {
	turn := ports.Turn{ComputerHelpConfigFile: "host.json", Tools: "none", AssistantMCPAddress: "http://127.0.0.1:8080/mcp", AssistantTools: []string{"say"}}
	args := Args(turn, "prompt", false)
	i, j := slices.Index(args, "--tools"), slices.Index(args, "--allowedTools")
	if i < 0 || j < 0 || args[i+1] != "WebSearch" || args[j+1] != "mcp__"+ports.AssistantMCPName+"__say,WebSearch" {
		t.Fatalf("incorrect local assistant grant %q", args)
	}
	turn.AssistantMCPAddress = ""
	turn.AssistantTools = nil
	if args = Args(turn, "prompt", false); args[slices.Index(args, "--tools")+1] != "" {
		t.Fatal("unrelated task gained builtins")
	}
}
