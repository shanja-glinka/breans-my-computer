package codexcli

import (
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// The helper of a computer task runs the frozen skill or role commands inside its own folder profile; a Work turn never carries them.
func TestHelperFolderProfileCarriesTheFrozenCommands(t *testing.T) {
	turn := ports.Turn{
		PersonalRoleMCPAddress: "http://127.0.0.1:1234/mcp", PersonalRoleMCPToken: "role-token",
		PersonalRoleTools: []orchv1.PersonalRoleTool{{Name: "make_xlsx"}},
	}
	ws := workProfile(t, "write")
	got := strings.Join(args(turn, "", nil, &ws), " ")
	if strings.Contains(got, "--invalid-personal-role-work-combination") {
		t.Fatalf("helper folder refused the frozen commands: %s", got)
	}
	for _, want := range []string{`mcp_servers.breans_personal_role.enabled_tools=["make_xlsx"]`, `"."="write"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("helper settings omit %q: %s", want, got)
		}
	}
	work := ws
	work.MCP = []orch.WorkMCP{{Name: "files"}}
	if got := strings.Join(args(turn, "", nil, &work), " "); !strings.Contains(got, "--invalid-personal-role-work-combination") {
		t.Fatalf("a Work profile took personal role tools: %s", got)
	}
	skilled := turn
	skilled.WorkSkillMCPAddress = "http://127.0.0.1:1/mcp"
	if got := strings.Join(args(skilled, "", nil, &ws), " "); !strings.Contains(got, "--invalid-personal-role-work-combination") {
		t.Fatalf("a Work skill turn took personal role tools: %s", got)
	}
}
