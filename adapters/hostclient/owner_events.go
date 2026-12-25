package hostclient

import (
	"context"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/ownereventsv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

var _ hostworker.FolderReports = (*Client)(nil)

// ReportNewFiles sends how many files came to the watched folders to Orchestrator on the host's own signed route (D-225 item 7).
func (c *Client) ReportNewFiles(ctx context.Context, folders []ownereventsv1.FolderFiles) error {
	var out ownereventsv1.Taken
	if err := c.http.Post(ctx, ownereventsv1.HostPath(c.hostID), hostv1.RouteClass, ownereventsv1.Files{Header: wire.V1(), Folders: folders}, &out); err != nil {
		return fmt.Errorf("report new files: %w", err)
	}
	return nil
}
