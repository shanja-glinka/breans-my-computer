package codexcli

import (
	"slices"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// A turn whose role may control the computer gets the Codex Computer Use client and keeps its namespace in the one code_mode list.
func TestComputerUseJoinsOnlyATurnThatMayControlTheComputer(t *testing.T) {
	turn := ports.Turn{Workdir: "/tmp/w", ProfileRequired: true, ComputerHelpAddress: "http://127.0.0.1:1/mcp", ComputerUseCommand: "/Users/o/.codex/computer-use/client"}
	argv := Args(turn, "", nil)
	if !slices.Contains(argv, `mcp_servers.computer_use.command="/Users/o/.codex/computer-use/client"`) || !slices.Contains(argv, `mcp_servers.computer_use.args=["-action","codex-computer-use"]`) {
		t.Fatalf("no Computer Use server: %q", argv)
	}
	modes := 0
	for i, a := range argv {
		if a == "-c" && i+1 < len(argv) && strings.HasPrefix(argv[i+1], "features.code_mode=") {
			modes++
			if !strings.Contains(argv[i+1], `"mcp__computer_use"`) {
				t.Fatalf("the code_mode list lost Computer Use: %s", argv[i+1])
			}
		}
	}
	if modes != 1 {
		t.Fatalf("code_mode settings: %d", modes)
	}
	turn.ComputerUseCommand = ""
	if slices.ContainsFunc(Args(turn, "", nil), func(a string) bool { return strings.Contains(a, "computer_use") }) {
		t.Fatal("a turn without the permission got Computer Use")
	}
}

func TestComputerUseUsesTheHostGrantForChatAndProtectedFallback(t *testing.T) {
	turn := ports.Turn{
		Workdir: "/tmp/work", ProfileRequired: true, Ephemeral: true,
		PersonalRoleMCPAddress: "http://127.0.0.1:1234/mcp", ComputerUseCommand: "/trusted/computer-use",
	}
	if argv := Args(turn, "", nil); !slices.Contains(argv, `mcp_servers.computer_use.command="/trusted/computer-use"`) ||
		!slices.ContainsFunc(argv, func(arg string) bool { return strings.Contains(arg, `"mcp__computer_use"`) }) {
		t.Fatalf("ordinary Chat lost the host grant in a personal-role turn: %q", argv)
	}
	// Hostworker omits the command for a protected fallback even though the role MCP remains available.
	turn.Ephemeral, turn.ComputerUseCommand = false, ""
	if argv := Args(turn, "", nil); !slices.Contains(argv, "--ignore-user-config") ||
		slices.ContainsFunc(argv, func(arg string) bool { return strings.Contains(arg, "computer_use") }) {
		t.Fatalf("protected fallback received raw Computer Use: %q", argv)
	}
}
