package modelapi

import (
	"context"
	"fmt"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// SupportsWorkspaceMCP reports whether the SDK can start host-configured stdio MCP servers under a workspace profile.
func (e *Executor) SupportsWorkspaceMCP() bool { return false }

// ProbeWorkspace reports that the SDK has no CLI filesystem or shell profile to run the folder canaries.
func (e *Executor) ProbeWorkspace(ctx context.Context, _, _ string, _ []string) (orch.CanaryReport, error) {
	if err := ctx.Err(); err != nil {
		return orch.CanaryReport{}, err
	}
	return orch.CanaryReport{}, fmt.Errorf("%w: model API has no CLI workspace profile", orch.ErrWorkspaceProfile)
}

// RunWorkspace runs a folderless Work turn using its pre-authorized loopback participant tools.
func (e *Executor) RunWorkspace(ctx context.Context, turn ports.Turn, workspace orch.WorkspaceProfile, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	if workspace.Mode != workbridgev1.WorkspaceNone || !workspace.NativeWorkSkills || workspace.Validate() != nil ||
		len(workspace.MCP) != 0 || turn.WorkSkillMCPAddress == "" || turn.ImagePrompt != "" || turn.CrossPerson {
		return ports.TurnResult{}, notStarted(orch.ErrWorkspaceProfile)
	}
	return e.Run(ctx, turn, events)
}
