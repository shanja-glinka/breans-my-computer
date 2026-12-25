package codexcli

import (
	"strconv"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// telegramCodexTurn is a Work turn that carries the Telegram tools the host offered it.
func telegramCodexTurn() ports.Turn {
	return ports.Turn{TelegramMCPAddress: "http://127.0.0.1:4321/mcp", TelegramMCPToken: "synthetic-token", TelegramTools: []string{"telegram_status", "telegram_dialogs"}}
}

func TestTelegramSettingsOfferExactlyTheHostToolsWithoutTheToken(t *testing.T) {
	settings := strings.Join(telegramSettings(telegramCodexTurn()), "\n")
	for _, want := range []string{"mcp_servers.breans_telegram.url=", "bearer_token_env_var=", "enabled_tools=[", "telegram_status", "telegram_dialogs"} {
		if !strings.Contains(settings, want) {
			t.Fatalf("settings lack %q: %s", want, settings)
		}
	}
	if strings.Contains(settings, "synthetic-token") {
		t.Fatal("the token reached a setting")
	}
	if got := telegramSettings(ports.Turn{}); got != nil {
		t.Fatalf("a turn without telegram has settings %v", got)
	}
}

func TestTelegramNamespaceJoinsTheCodeModeSetting(t *testing.T) {
	argv := withTelegramNamespace([]string{"-c", "features.code_mode={enabled=false,direct_only_tool_namespaces=[" + strconv.Quote("mcp__other") + "]}"}, telegramCodexTurn())
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "mcp__breans_telegram") || !strings.Contains(joined, "mcp__other") {
		t.Fatalf("code mode namespaces: %s", joined)
	}
	plain := []string{"-c", "x=1"}
	if got := withTelegramNamespace(plain, ports.Turn{}); strings.Join(got, " ") != "-c x=1" {
		t.Fatalf("a turn without telegram changed argv: %v", got)
	}
}
