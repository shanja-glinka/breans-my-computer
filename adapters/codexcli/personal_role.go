package codexcli

import (
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const personalRoleTokenEnv = "BREANS_PERSONAL_ROLE_TOKEN"

func personalRoleSettings(turn ports.Turn) []string {
	if turn.PersonalRoleMCPAddress == "" {
		return nil
	}
	prefix := "mcp_servers." + ports.PersonalRoleMCPName + "."
	return []string{
		prefix + "url=" + productFilesystemKey(turn.PersonalRoleMCPAddress),
		prefix + "bearer_token_env_var=" + productFilesystemKey(personalRoleTokenEnv),
		prefix + "required=true",
		prefix + "enabled_tools=" + tomlList(ports.PersonalRoleToolNames(turn.PersonalRoleTools)),
		prefix + `default_tools_approval_mode="auto"`,
		prefix + "tool_timeout_sec=150",
	}
}
