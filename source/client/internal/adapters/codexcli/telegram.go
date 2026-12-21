package codexcli

import (
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// telegramTokenEnv names the environment variable of the Telegram token; the token itself is never written to a file or an argument.
const telegramTokenEnv = "BREANS_TELEGRAM_TOKEN"

// telegramSettings are the -c settings of the Telegram tool server of a turn: its private loopback address, the token read from the
// environment, and exactly the tools the host offered the turn. The server is optional for the turn, so a failed start does not refuse it.
// It is empty for every other turn.
func telegramSettings(turn ports.Turn) []string {
	if turn.TelegramMCPAddress == "" {
		return nil
	}
	prefix := "mcp_servers." + ports.TelegramMCPName + "."
	return []string{
		prefix + "url=" + productFilesystemKey(turn.TelegramMCPAddress),
		prefix + "bearer_token_env_var=" + productFilesystemKey(telegramTokenEnv),
		prefix + "required=false",
		prefix + "enabled_tools=" + tomlList(turn.TelegramTools),
		prefix + "default_tools_approval_mode=\"auto\"",
		prefix + "tool_timeout_sec=120",
	}
}

// withTelegramNamespace names the Telegram server among the direct namespaces of the code-mode setting, so its tools stay model-visible
// beside the others. It runs after the assistant namespace, and it changes nothing for a turn without Telegram tools.
func withTelegramNamespace(argv []string, turn ports.Turn) []string {
	if turn.TelegramMCPAddress == "" {
		return argv
	}
	return withDirectNamespace(argv, "mcp__"+ports.TelegramMCPName)
}
