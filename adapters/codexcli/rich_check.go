package codexcli

import (
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// richCheckTokenEnv is the variable that carries the bearer of the rich_check server to the CLI, never its command line.
const richCheckTokenEnv = "BREANS_RICH_CHECK_TOKEN" //nolint:gosec // G101 false positive: the name of an environment variable, not a credential

// richCheckNamespace is the model-visible namespace of the server the host serves for a turn of the rich-check policy.
const richCheckNamespace = "mcp__breans"

// richCheckSettings declares the one server of a turn whose policy is [producttools.RichCheckPolicy] and allows its one tool: the
// turn has no product catalogue, so nothing else of the product is reachable. The code-mode list names this server directly; the
// computer-help list (computerHelpSettings) repeats it when both servers are present, because only the last list stays.
func richCheckSettings(t ports.Turn) []string {
	if t.RichCheckAddress == "" {
		return nil
	}
	tools := []string{producttools.OpRichCheck}
	if t.Tools == producttools.FactsPolicy {
		tools = append(tools, producttools.OpReadPage, producttools.OpCite)
	}
	return []string{
		fmt.Sprintf("mcp_servers.breans.url=%q", t.RichCheckAddress),
		"mcp_servers.breans.bearer_token_env_var=" + fmt.Sprintf("%q", richCheckTokenEnv),
		"mcp_servers.breans.required=true",
		"mcp_servers.breans.enabled_tools=" + tomlList(tools),
		"mcp_servers.breans.default_tools_approval_mode=\"auto\"",
		"mcp_servers.breans.tool_timeout_sec=30",
		"features.code_mode={enabled=false,direct_only_tool_namespaces=" + tomlList(richCheckNamespaces(t)) + "}",
	}
}

// richCheckNamespaces is the list of directly visible namespaces of a turn of the rich-check policy: the check, and the frozen
// personal role tools when the turn has them.
func richCheckNamespaces(t ports.Turn) []string {
	namespaces := []string{richCheckNamespace}
	if t.PersonalRoleMCPAddress != "" {
		namespaces = append(namespaces, "mcp__"+ports.PersonalRoleMCPName)
	}
	return namespaces
}
