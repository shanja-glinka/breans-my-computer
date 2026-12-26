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
	if err := in.ValidateCall(); err != nil {
		return false, "invalid_role_call", "", err
	}
	var out orchv1.PersonalRoleToolHostResponse
	if err := c.http.Post(ctx, orchv1.PersonalRoleToolPath, hostv1.RouteClass, in, &out); err != nil {
		return false, "", "", translate(err)
	}
	if !out.Allowed {
		return false, out.Reason, "", nil
	}
	return true, out.Reason, out.OwnerWords, nil
}
