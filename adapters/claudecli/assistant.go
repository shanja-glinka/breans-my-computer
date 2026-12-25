package claudecli

import (
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// assistantMCPServer is the mcpServers entry of the assistant tool server of a local turn: its loopback address and its bearer token.
func assistantMCPServer(t ports.Turn) map[string]any {
	return map[string]any{
		"type": "http", "url": t.AssistantMCPAddress, "alwaysLoad": true,
		"headers": map[string]string{"Authorization": "Bearer " + t.AssistantMCPToken},
	}
}

// assistantAllowedTools is the --allowedTools list of the assistant tools: exactly one rule for each tool of the frozen list.
func assistantAllowedTools(t ports.Turn) []string {
	allowed := make([]string, 0, len(t.AssistantTools))
	for _, name := range t.AssistantTools {
		allowed = append(allowed, mcpToolRule(ports.AssistantMCPName, name))
	}
	return allowed
}
