package hostclient

import (
	"context"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
)

// ReportLoad sends what the machine of this worker measured.
func (c *Client) ReportLoad(ctx context.Context, load orch.WorkerLoad) error {
	in := hostv1.LoadRequest{Header: wire.V1(), CPUPercent: load.CPUPercent, MemoryTotal: load.MemoryTotal, MemoryAvailable: load.MemoryAvailable, DiskTotal: load.DiskTotal, DiskAvailable: load.DiskAvailable}
	return c.http.Post(ctx, hostv1.LoadPath(c.hostID), hostv1.RouteClass, in, &hostv1.LoadResponse{})
}
