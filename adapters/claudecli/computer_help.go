package claudecli

import (
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// richCheckServerName is the name of the server of a turn of the rich-check policy; the turn has no product catalogue, so the name
// of the catalogue server is free (the allowed tool is mcp__breans__rich_check, as on every other surface).
const richCheckServerName = "breans"

func computerHelpConfig(address, token string) map[string]any {
	return map[string]any{"type": "http", "url": address, "alwaysLoad": true, "headers": map[string]string{"Authorization": "Bearer " + token}}
}

// hostOwnedServers is the mcpServers object of a non-catalogue turn: the computer-help signal server and the rich_check server,
// each only when the host started it for this turn.
func hostOwnedServers(t ports.Turn) map[string]any {
	servers := map[string]any{}
	if t.ComputerHelpAddress != "" {
		servers["breans_computer"] = computerHelpConfig(t.ComputerHelpAddress, t.ComputerHelpToken)
	}
	if t.RichCheckAddress != "" {
		servers[richCheckServerName] = computerHelpConfig(t.RichCheckAddress, t.RichCheckToken)
	}
	if t.AssistantMCPAddress != "" {
		servers[ports.AssistantMCPName] = assistantMCPServer(t)
	}
	if t.TelegramMCPAddress != "" {
		servers[ports.TelegramMCPName] = telegramMCPServer(t)
	}
	return servers
}

// hostOwnedAllowedTools is the --allowedTools list that goes with [hostOwnedServers]: exactly the one tool of each server and no
// wildcard.
func hostOwnedAllowedTools(t ports.Turn) []string {
	var allowed []string
	// A turn without rich_check keeps its computer_help entry as before; a local assistant turn offers only its own actions.
	if t.ComputerHelpAddress != "" || (t.RichCheckAddress == "" && t.AssistantMCPAddress == "" && t.TelegramMCPAddress == "") {
		allowed = append(allowed, "mcp__breans_computer__computer_help")
	}
	if t.RichCheckAddress != "" {
		allowed = append(allowed, "mcp__"+richCheckServerName+"__"+producttools.OpRichCheck)
		if t.Tools == producttools.FactsPolicy {
			allowed = append(allowed, "mcp__"+richCheckServerName+"__"+producttools.OpReadPage, "mcp__"+richCheckServerName+"__"+producttools.OpCite)
		}
	}
	allowed = append(allowed, assistantAllowedTools(t)...)
	allowed = append(allowed, telegramAllowedTools(t)...)
	return allowed
}
