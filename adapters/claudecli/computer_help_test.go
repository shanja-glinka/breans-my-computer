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

type helperReadEvidence struct{ foreign, done bool }

func (*helperReadEvidence) File(string)    {}
func (*helperReadEvidence) Command(string) {}
func (r *helperReadEvidence) Foreign()     { r.foreign = true }
func (r *helperReadEvidence) Complete()    { r.done = true }

func TestClaudeHelperPageAndForeignTools(t *testing.T) {
	ws := workProfile(t, "write")
	turn := ports.Turn{ComputerHelpAddress: "http://127.0.0.1:1234/mcp", ComputerHelpToken: "token", HelperPages: true}
	settings, _, cleanup, err := workSkillFiles(t.TempDir(), ws, nil, testCLITmp, turn)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if raw, err := os.ReadFile(settings); err != nil || !strings.Contains(string(raw), "mcp__breans_computer__page_look") {
		t.Fatalf("missing page_look: %s, %v", raw, err)
	}
	for tool, want := range map[string]bool{"Write": false, "StructuredOutput": false, "mcp__breans_computer__computer_help": false, "mcp__breans_computer__page_look": false, "mcp__breans_personal_role__mail": true, "WebSearch": true, "WebFetch": true, "unknown": true} {
		raw := `{"type":"system","subtype":"init"}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"` + tool + `","input":{"file":"index.html","file_path":"index.html"}}]}}
{"type":"result","subtype":"success","result":"ok"}`
		var reads helperReadEvidence
		if _, err := parseTurn([]byte(raw), nil, false, &reads); err != nil || !reads.done || reads.foreign != want {
			t.Errorf("%s: %+v %v", tool, reads, err)
		}
	}
}
