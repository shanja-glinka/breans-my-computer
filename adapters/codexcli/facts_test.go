package codexcli

import (
	"slices"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/codexhistory"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestFactsPermissionDoesNotChangeOtherCodexArguments pins complete argument vectors across the policy selection.
func TestFactsPermissionDoesNotChangeOtherCodexArguments(t *testing.T) {
	common := []string{"exec", "--json", "--skip-git-repo-check", "--ignore-user-config", "--ignore-rules", "-c", "project_doc_max_bytes=0", "-c", "agents.enabled=false", "-c", "features.multi_agent_v2=false", "-c", "features.multi_agent=false", "-c", "skills.include_instructions=false", "-c", "features.plugins=false", "-c", "features.recommended_plugins=false"}
	expected := func(settings []string, strict bool, tail ...string) []string {
		argv := slices.Clone(common)
		for _, s := range settings {
			argv = append(argv, "-c", s)
		}
		if strict {
			argv = append(argv, "--strict-config")
		}
		argv = append(argv, "-c", codexhistory.Setting)
		return append(argv, tail...)
	}
	check := func(got, want []string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	turn := ports.Turn{RichCheckAddress: "http://127.0.0.1:7/mcp"}
	old := []string{`mcp_servers.breans.url="http://127.0.0.1:7/mcp"`, `mcp_servers.breans.bearer_token_env_var="BREANS_RICH_CHECK_TOKEN"`, "mcp_servers.breans.required=true", `mcp_servers.breans.enabled_tools=["rich_check"]`, `mcp_servers.breans.default_tools_approval_mode="auto"`, "mcp_servers.breans.tool_timeout_sec=30", `features.code_mode={enabled=false,direct_only_tool_namespaces=["mcp__breans"]}`}
	for _, policy := range []string{"none", producttools.RichCheckPolicy} {
		turn.Tools = policy
		check(argsWith(turn, "", nil, nil, true), expected(old, false, "-s", "read-only", "-C", "", "-"))
	}
	turn.Tools = producttools.FactsPolicy
	old[3] = `mcp_servers.breans.enabled_tools=["rich_check","read_page","cite"]`
	check(argsWith(turn, "", nil, nil, true), expected(append(old, `web_search="live"`), false, "-s", "read-only", "-C", "", "-"))
	catalog := ports.Turn{Tools: producttools.Catalog}
	check(argsWith(catalog, "", nil, nil, true), expected(append(productSettings(catalog), webSearchSetting(true)), true, "-C", "", "-"))
	ws := orch.WorkspaceProfile{Folder: "/work", Mode: "read"}
	check(argsWith(ports.Turn{}, "", nil, &ws, false), expected(workspaceSettings(ws, []string{"", "", "", "", ""}), true, "-C", "/work", "-"))
	resumed := expected(nil, false, "-c", `sandbox_mode="read-only"`, "existing", "-")
	check(Args(ports.Turn{Mode: ports.TurnResume, NativeHandle: "existing"}, "", nil), slices.Insert(resumed, 1, "resume"))
	events := make(chan ports.TurnEvent, 3)
	_, _ = parseTurn([]byte(`{"type":"item.completed","item":{"type":"web_search","query":"private"}}`), events, true, nil)
	if len(events) == 0 {
		t.Fatal("missing web event")
	}
	if e := <-events; e.Type != "web_search" || len(e.Body) != 0 {
		t.Fatal(e)
	}
}
