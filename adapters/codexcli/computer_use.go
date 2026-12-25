package codexcli

import (
	"strconv"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// computerUseServer is the MCP name of Codex Computer Use in a turn; its tools are the model-visible namespace mcp__computer_use.
const computerUseServer = "computer_use"

// computerUseSettings gives a turn whose role may control the owner's computer the host's lease-aware Computer Use bridge
// (D-155, D-187 item 7). The host supplies the bridge only for profiles that allow Computer Use.
func computerUseSettings(turn ports.Turn) []string {
	if turn.ComputerUseCommand == "" {
		return nil
	}
	prefix := "mcp_servers." + computerUseServer + "."
	return []string{
		prefix + "command=" + strconv.Quote(turn.ComputerUseCommand),
		prefix + `args=["-action",` + strconv.Quote(clisupport.CodexDesktopAction) + `]`,
		prefix + `default_tools_approval_mode="auto"`,
		prefix + "tool_timeout_sec=120",
	}
}

// withComputerUseNamespace adds the Computer Use namespace to the one features.code_mode list of argv, so a turn that names its
// direct namespaces keeps Computer Use among them.
func withComputerUseNamespace(argv []string, turn ports.Turn) []string {
	if turn.ComputerUseCommand == "" {
		return argv
	}
	const marker = "direct_only_tool_namespaces=["
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] != "-c" || !strings.HasPrefix(argv[i+1], "features.code_mode=") {
			continue
		}
		at := strings.Index(argv[i+1], marker)
		if at < 0 {
			continue
		}
		at += len(marker)
		entry := strconv.Quote("mcp__" + computerUseServer)
		if argv[i+1][at] != ']' {
			entry += ","
		}
		argv[i+1] = argv[i+1][:at] + entry + argv[i+1][at:]
	}
	return argv
}
