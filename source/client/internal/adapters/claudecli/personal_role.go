package claudecli

import (
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func personalRoleAllowedTools(turn ports.Turn) []string {
	names := ports.PersonalRoleToolNames(turn.PersonalRoleTools)
	allowed := make([]string, len(names))
	for i, name := range names {
		allowed[i] = mcpToolRule(ports.PersonalRoleMCPName, name)
	}
	return allowed
}

func personalRoleMCPServer(turn ports.Turn) map[string]any {
	return map[string]any{
		"type": "http", "url": turn.PersonalRoleMCPAddress, "alwaysLoad": true,
		"headers": map[string]string{"Authorization": "Bearer " + turn.PersonalRoleMCPToken},
	}
}
