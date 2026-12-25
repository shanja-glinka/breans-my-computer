package claudecli

import (
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// helperWorkspace reports whether a folder profile belongs to the helper of a computer task (IMPL-085, D-195 item 12): a writable
// folder with no Work MCP servers, no Work skill tools and no Telegram tools. Only such a profile may carry the frozen role or skill
// commands, with the same rights the Codex helper has; a Work turn never does.
func helperWorkspace(turn ports.Turn, ws orch.WorkspaceProfile) bool {
	return ws.Mode == workbridgev1.WorkspaceWrite && len(ws.MCP) == 0 && turn.WorkSkillMCPAddress == "" && turn.TelegramMCPAddress == ""
}
