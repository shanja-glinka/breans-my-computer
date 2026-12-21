package codexcli

import (
	"slices"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	tools "github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

const workSkillTokenEnv = "BREANS_WORK_SKILL_TOKEN" //nolint:gosec // environment variable name, never a credential

func workSkillSettings(t ports.Turn, ws orch.WorkspaceProfile) []string {
	if t.WorkSkillMCPAddress == "" {
		return nil
	}
	prefix := "mcp_servers." + ports.WorkParticipantMCPName + "."
	namespaces := []string{"mcp__" + ports.WorkParticipantMCPName}
	for _, server := range ws.MCP {
		namespaces = append(namespaces, "mcp__"+orch.MCPNameSegment(server.Name))
	}
	// The tool of a role runs a program for up to workruntime.ToolRunTimeout; the CLI waits for it longer than for a read.
	timeout := "30"
	if slices.Contains(t.WorkSkillNames, workskillv1.OperationTool) {
		timeout = "150"
	}
	return []string{
		prefix + "url=" + productFilesystemKey(t.WorkSkillMCPAddress),
		prefix + "bearer_token_env_var=" + productFilesystemKey(workSkillTokenEnv),
		prefix + "required=true",
		// The catalog the Work admission froze, and beside it the check of the look of a message (D-183 item 5), which the server offers
		// outside the catalog.
		prefix + "enabled_tools=" + tomlList(append(slices.Clone(t.WorkSkillNames), tools.OpRichCheck)),
		prefix + `default_tools_approval_mode="auto"`,
		prefix + "tool_timeout_sec=" + timeout,
		`features.code_mode={enabled=false,direct_only_tool_namespaces=` + tomlList(namespaces) + `}`,
	}
}
