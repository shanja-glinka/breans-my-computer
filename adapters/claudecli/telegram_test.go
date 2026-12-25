package claudecli

import (
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// telegramTurn is a personal Work turn that carries the Telegram tools the host offered it.
func telegramTurn() ports.Turn {
	return ports.Turn{TelegramMCPAddress: "http://127.0.0.1:4321/mcp", TelegramMCPToken: "synthetic-token", TelegramTools: []string{"telegram_status", "telegram_dialogs"}}
}

func TestTelegramServerAndRulesCarryExactlyTheOfferedTools(t *testing.T) {
	turn := telegramTurn()
	server, ok := hostOwnedServers(turn)[ports.TelegramMCPName].(map[string]any)
	if !ok || server["url"] != turn.TelegramMCPAddress {
		t.Fatalf("telegram server not offered: %v", server)
	}
	want := []string{mcpToolRule(ports.TelegramMCPName, "telegram_status"), mcpToolRule(ports.TelegramMCPName, "telegram_dialogs")}
	if got := telegramAllowedTools(turn); !slices.Equal(got, want) {
		t.Fatalf("allow rules %v, want %v", got, want)
	}
	if got := hostOwnedAllowedTools(turn); !slices.Contains(got, want[0]) || !slices.Contains(got, want[1]) {
		t.Fatalf("host owned rules miss telegram: %v", got)
	}
}

func TestTelegramRulesAreAbsentFromTurnsWithoutTelegram(t *testing.T) {
	if _, ok := hostOwnedServers(ports.Turn{})[ports.TelegramMCPName]; ok {
		t.Fatal("a turn without telegram offers its server")
	}
	if got := telegramAllowedTools(ports.Turn{}); len(got) != 0 {
		t.Fatalf("a turn without telegram has rules %v", got)
	}
}
