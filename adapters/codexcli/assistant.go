package codexcli

import (
	"strconv"
	"strings"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// assistantTokenEnv names the environment variable of the assistant token; the token itself is never written to a file or an argument.
const assistantTokenEnv = "BREANS_ASSISTANT_TOKEN"

// assistantSettings are the -c settings of the assistant tool server of a local turn: its private loopback address, the token read from the
// environment and exactly the tools of the frozen list. It is empty for every other turn.
func assistantSettings(turn ports.Turn) []string {
	if turn.AssistantMCPAddress == "" {
		return nil
	}
	prefix := "mcp_servers." + ports.AssistantMCPName + "."
	return []string{
		prefix + "url=" + productFilesystemKey(turn.AssistantMCPAddress),
		prefix + "bearer_token_env_var=" + productFilesystemKey(assistantTokenEnv),
		prefix + "required=true",
		prefix + "enabled_tools=" + tomlList(turn.AssistantTools),
		prefix + `default_tools_approval_mode="auto"`,
		prefix + "tool_timeout_sec=60",
	}
}

// withAssistantNamespace names the assistant server among the direct namespaces of the code-mode setting the argv carries, or adds one.
func withAssistantNamespace(argv []string, turn ports.Turn) []string {
	if turn.AssistantMCPAddress == "" {
		return argv
	}
	return withDirectNamespace(argv, "mcp__"+ports.AssistantMCPName)
}

// withDirectNamespace names one MCP namespace among the direct namespaces of the code-mode setting the argv carries, or adds one.
// It runs after finalCodeMode, so at most one such setting is left to change: the same rule withComputerUseNamespace follows.
func withDirectNamespace(argv []string, namespace string) []string {
	entry := strconv.Quote(namespace)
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
		if strings.Contains(argv[i+1], entry) {
			return argv
		}
		if at < len(argv[i+1]) && argv[i+1][at] != ']' {
			entry += ","
		}
		argv[i+1] = argv[i+1][:at] + entry + argv[i+1][at:]
		return argv
	}
	return append(argv, "-c", "features.code_mode={enabled=false,direct_only_tool_namespaces=["+entry+"]}")
}
