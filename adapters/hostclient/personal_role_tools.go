package hostclient

import (
	"context"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

var _ ports.PersonalRoleToolLink = (*Client)(nil)

// PersonalRoleTool asks the current Orchestrator assignment to authorize one task-frozen role tool call.
func (c *Client) PersonalRoleTool(ctx context.Context, attemptID string, fence int64, toolName string, arguments map[string]string) (allowed bool, reason, ownerWords string, err error) {
	in := orchv1.PersonalRoleToolHostRequest{Header: wire.V1(), AttemptID: attemptID, Fence: fence, ToolName: toolName, Arguments: arguments}
	out, err := c.ConfirmVariableRole(ctx, in)
	if err != nil || !out.Allowed {
		return false, out.Reason, "", err
	}
	return true, out.Reason, out.OwnerWords, nil
}

// ConfirmVariableRole posts a signed role authorization including a per-command ID when variables are used.
func (c *Client) ConfirmVariableRole(ctx context.Context, in orchv1.PersonalRoleToolHostRequest) (out orchv1.PersonalRoleToolHostResponse, err error) {
	if err := in.ValidateCall(); err != nil {
		return orchv1.PersonalRoleToolHostResponse{Reason: "invalid_role_call"}, err
	}

	if err := c.http.Post(ctx, orchv1.PersonalRoleToolPath, hostv1.RouteClass, in, &out); err != nil {
		return out, translate(err)
	}
	return out, nil
}
