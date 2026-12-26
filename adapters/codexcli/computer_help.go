package codexcli

import (
	"fmt"
	"slices"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func computerHelpSettings(t ports.Turn, ws *orch.WorkspaceProfile) []string {
	if t.ComputerHelpAddress == "" {
		return nil
	}
	var granted []orch.WorkMCP
	if ws != nil {
		granted = ws.MCP
	}
	name := orch.ComputerHelpServerName(granted)
	namespaces := []string{"mcp__" + name}
	if t.Tools == "product-read-v1" {
		namespaces = append(namespaces, "mcp__breans")
	} else if ws != nil {
		for _, server := range ws.MCP {
			namespaces = append(namespaces, "mcp__"+orch.MCPNameSegment(server.Name))
		}
		if t.WorkSkillMCPAddress != "" {
			namespaces = append(namespaces, "mcp__"+ports.WorkParticipantMCPName)
		}
	}
	if t.PersonalRoleMCPAddress != "" {
		// The frozen personal role tools of a product-catalogue or personal-profile turn stay model-visible beside the help tool:
		// this list replaces the one productSettings or profileSettings wrote (D-155 with D-156).
		namespaces = append(namespaces, "mcp__"+ports.PersonalRoleMCPName)
	}
	if t.RichCheckAddress != "" && !slices.Contains(namespaces, richCheckNamespace) {
		// The list below replaces the one richCheckSettings wrote: the check stays model-visible beside the help tool.
		namespaces = append(namespaces, richCheckNamespace)
	}
	tools := []string{"computer_help"}
	if t.HelperPages {
		tools = append(tools, "page_look")
	}
	prefix := "mcp_servers." + name + "."
	return []string{fmt.Sprintf(prefix+"url=%q", t.ComputerHelpAddress), prefix + `bearer_token_env_var="BREANS_COMPUTER_HELP_TOKEN"`, prefix + `required=true`, prefix + "enabled_tools=" + tomlList(tools), prefix + `default_tools_approval_mode="auto"`, `features.code_mode={enabled=false,direct_only_tool_namespaces=` + tomlList(namespaces) + `}`}
}
