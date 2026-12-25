package hostclient

import (
	"context"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/skillcatalogv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

var _ hostworker.LocalSkillsSink = (*Client)(nil)

// SyncSkills implements [hostworker.LocalSkillsSink]: one part of the report of the skills of this computer goes to Orchestrator on
// the host's own signed route, which names the owner from the record of the computer (IMPL-085).
func (c *Client) SyncSkills(ctx context.Context, report skillcatalogv1.ComputerReport) (skillcatalogv1.ComputerSyncResponse, error) {
	report.Header = wire.V1()
	var out skillcatalogv1.ComputerSyncResponse
	if err := c.http.Post(ctx, skillcatalogv1.HostSyncPath(c.hostID), hostv1.RouteClass, report, &out); err != nil {
		return skillcatalogv1.ComputerSyncResponse{}, fmt.Errorf("sync computer skills: %w", err)
	}
	return out, nil
}
