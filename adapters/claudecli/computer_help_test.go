package claudecli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestComputerHelpPreservesThePreviouslyGrantedWorkServer(t *testing.T) {
	ws := workProfile(t, "write")
	ws.MCP = []orch.WorkMCP{{Name: "breans_computer", Command: "/bin/original", Tools: []string{"keep_tool"}}}
	if err := ws.Validate(); err != nil {
		t.Fatal(err)
	}
	settings, mcp, cleanup, err := workSkillFiles(t.TempDir(), ws, nil, testCLITmp, ports.Turn{ComputerHelpAddress: "http://127.0.0.1:1234/mcp", ComputerHelpToken: "token"})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	raw, err := os.ReadFile(mcp)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Servers map[string]struct{ Command, URL string } `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 2 || cfg.Servers["breans_computer"].Command != "/bin/original" || cfg.Servers["breans_computer_2"].URL != "http://127.0.0.1:1234/mcp" {
		t.Fatalf("granted server overwritten: %s", raw)
	}
	permissions, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"mcp__breans_computer__keep_tool", "mcp__breans_computer_2__computer_help"} {
		if !strings.Contains(string(permissions), tool) {
			t.Fatalf("tool %s lost: %s", tool, permissions)
		}
	}
}
