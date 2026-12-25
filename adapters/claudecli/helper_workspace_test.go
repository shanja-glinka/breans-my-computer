package claudecli

import (
	"os"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// A computer task's helper on Claude gets its folder with the frozen skill commands, as the Codex helper does (IMPL-085); a Work
// profile still never takes personal role tools.
func TestHelperFolderProfileCarriesTheFrozenCommands(t *testing.T) {
	turn := ports.Turn{
		PersonalRoleMCPAddress: "http://127.0.0.1:1234/mcp", PersonalRoleMCPToken: "role-token",
		PersonalRoleTools: []orchv1.PersonalRoleTool{{Name: "doc_from_table"}},
	}
	ws := workProfile(t, "write")
	if !helperWorkspace(turn, ws) {
		t.Fatal("the helper's folder was not recognised")
	}
	settings, mcp, cleanup, err := workSkillFiles(t.TempDir(), ws, nil, "", turn)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	rawSettings, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	rawMCP, err := os.ReadFile(mcp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawSettings), "mcp__"+ports.PersonalRoleMCPName+"__doc_from_table") || !strings.Contains(string(rawMCP), ports.PersonalRoleMCPName) {
		t.Fatalf("helper settings omit the frozen commands: %s %s", rawSettings, rawMCP)
	}
	work := ws
	work.MCP = []orch.WorkMCP{{Name: "files"}}
	read := workProfile(t, "read")
	telegram := turn
	telegram.TelegramMCPAddress = "http://127.0.0.1:1/mcp"
	if helperWorkspace(turn, work) || helperWorkspace(turn, read) || helperWorkspace(telegram, ws) {
		t.Fatal("a Work profile was taken for a helper's folder")
	}
}
