package claudecli

import (
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// telegramMCPServer is the mcpServers entry of the Telegram tool server of a turn: its loopback address and its bearer token.
func telegramMCPServer(t ports.Turn) map[string]any {
	return map[string]any{
		"type": "http", "url": t.TelegramMCPAddress, "alwaysLoad": true,
		"headers": map[string]string{"Authorization": "Bearer " + t.TelegramMCPToken},
	}
}

// telegramAllowedTools is the allow list of the Telegram tools of a turn: exactly one rule for each tool the host offered the turn.
func telegramAllowedTools(t ports.Turn) []string {
	allowed := make([]string, 0, len(t.TelegramTools))
	for _, name := range t.TelegramTools {
		allowed = append(allowed, mcpToolRule(ports.TelegramMCPName, name))
	}
	return allowed
}
