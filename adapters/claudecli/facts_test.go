package claudecli

import (
	"slices"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestFactsPermissionDoesNotChangeOtherClaudeArguments pins complete argument vectors of the adjacent policies.
func TestFactsPermissionDoesNotChangeOtherClaudeArguments(t *testing.T) {
	base := func(native string, rest ...string) []string {
		return append([]string{"-p", "--output-format", "stream-json", "--verbose", "--tools", native, "--strict-mcp-config", "--permission-mode", "dontAsk"}, rest...)
	}
	check := func(got, want []string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	turn := ports.Turn{ComputerHelpConfigFile: "config", RichCheckAddress: "http://127.0.0.1:7/mcp"}
	for _, policy := range []string{"none", producttools.RichCheckPolicy} {
		turn.Tools = policy
		check(turnArgs(turn, "", false, true), base("", "--mcp-config", "config", "--allowedTools", "mcp__breans__rich_check"))
	}
	turn.Tools = producttools.FactsPolicy
	turn.ProfileRequired = true
	turn.NativeSettingsFile = "profile"
	check(turnArgs(turn, "", false, true), base("WebSearch", "--mcp-config", "config", "--allowedTools", "mcp__breans__rich_check,mcp__breans__read_page,mcp__breans__cite,WebSearch", "--setting-sources", "", "--settings", "profile"))
	check(turnArgs(ports.Turn{Tools: producttools.Catalog, MCPConfigFile: "catalog", NativeSettingsFile: "settings"}, "", false, true), base("WebSearch", "--mcp-config", "catalog", "--setting-sources", "", "--settings", "settings", "--allowedTools", "mcp__breans__*,WebSearch"))
	check(workArgs(ports.Turn{}, "", false, orch.WorkspaceProfile{Mode: "read"}, "settings", "work"), base("Bash,Read,Glob,Grep", "--setting-sources", "", "--settings", "settings", "--mcp-config", "work"))
	check(Args(ports.Turn{Mode: ports.TurnResume, NativeHandle: "existing"}, "", false), base("", "--resume", "existing"))
	events := make(chan ports.TurnEvent, 3)
	_, _ = parseTurn([]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"WebSearch","input":{"query":"private"}}]}}`), events, true, nil)
	if len(events) == 0 {
		t.Fatal("missing web event")
	}
	if e := <-events; e.Type != "web_search" || strings.Contains(string(e.Body), "private") {
		t.Fatal(e)
	}
}
