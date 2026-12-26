package orchestration

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
)

// MaySignalComputerHelp excludes shared, cross-person and computer-cooperator runs before tool declaration.
func MaySignalComputerHelp(personal bool, owner, requester string, computer bool) bool {
	return personal && owner != "" && owner == requester && !computer
}

// ValidComputerHelpCall validates the closed, bounded model arguments without accepting identity fields.
func ValidComputerHelpCall(need, diagnosis, instruction string) bool {
	switch need {
	case "desktop_tool", "desktop_permission", "gui_session", "cli_missing", "provider_login", "other", "task", "role", "skill":
	default:
		return false
	}
	return utf8.ValidString(diagnosis) && utf8.ValidString(instruction) && strings.TrimSpace(diagnosis) != "" && strings.TrimSpace(instruction) != "" && utf8.RuneCountInString(diagnosis) <= 600 && utf8.RuneCountInString(instruction) <= 2000
}

// ComputerHelpKnowledge is the short app-owned layer for an owner's personal-computer run.
const ComputerHelpKnowledge = contextstate.ComputerHelpKnowledgeLayer

// ComputerHelpServerName preserves every granted Work MCP server, including names used by earlier configurations.
func ComputerHelpServerName(servers []WorkMCP) string {
	occupied := make(map[string]bool, len(servers))
	for _, server := range servers {
		occupied[MCPNameSegment(server.Name)] = true
	}
	name := "breans_computer"
	for n := 2; occupied[name]; n++ {
		name = fmt.Sprintf("breans_computer_%d", n)
	}
	return name
}
