package claudecli

import (
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

func TestPersonalRoleClaudeConfigAllowsOnlyFrozenRoleTools(t *testing.T) {
	turn := ports.Turn{
		ProfileRequired: true, PersonalRoleMCPAddress: "http://127.0.0.1:1234/mcp", PersonalRoleMCPToken: "role-token", MCPConfigFile: "/tmp/personal-role-mcp.json",
		PersonalRoleTools: []orchv1.PersonalRoleTool{{Name: "read_source"}, {Name: "pm2.list"}},
	}
	got := strings.Join(Args(turn, "", false), " ")
	for _, want := range []string{
		"--mcp-config /tmp/personal-role-mcp.json",
		"mcp__breans_personal_role__read_source",
		"mcp__breans_personal_role__pm2_list",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("personal role Claude args omit %q: %s", want, got)
		}
	}
	if strings.Contains(got, "mcp__breans_work") || strings.Contains(got, "work_list") {
		t.Fatalf("personal role turn exposed Work tools: %s", got)
	}
	server := personalRoleMCPServer(turn)
	if server["url"] != turn.PersonalRoleMCPAddress || server["alwaysLoad"] != true {
		t.Fatalf("personal MCP server config = %#v", server)
	}
}
