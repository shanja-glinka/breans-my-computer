package codexcli

import (
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

func TestPersonalRoleToolsUseOnlyTheFrozenPersonalMCPNamespace(t *testing.T) {
	turn := ports.Turn{
		ProfileRequired: true, PersonalRoleMCPAddress: "http://127.0.0.1:1234/mcp", PersonalRoleMCPToken: "role-token",
		PersonalRoleTools: []orchv1.PersonalRoleTool{{Name: "read_source"}, {Name: "update_note"}},
	}
	got := strings.Join(args(turn, "", nil, nil), " ")
	for _, want := range []string{
		"mcp_servers.breans_personal_role.url=",
		"mcp_servers.breans_personal_role.bearer_token_env_var=",
		`mcp_servers.breans_personal_role.enabled_tools=["read_source","update_note"]`,
		`mcp_servers.breans_personal_role.default_tools_approval_mode="auto"`,
		`direct_only_tool_namespaces=["mcp__breans_personal_role"]`,
		`features.shell_tool=false`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("personal role Codex settings omit %q: %s", want, got)
		}
	}
	if strings.Contains(got, "mcp__breans_work") || strings.Contains(got, "work_list") {
		t.Fatalf("personal role turn exposed Work tools: %s", got)
	}
}
