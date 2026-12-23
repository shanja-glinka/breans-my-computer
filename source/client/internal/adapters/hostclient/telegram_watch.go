package hostclient

import (
	"context"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

var _ hostworker.TelegramWatchSink = (*Client)(nil)

// SyncTelegramWatches implements [hostworker.TelegramWatchSink]: the reports of the chats this computer watches go to Orchestrator on the
// host's own signed route, and the answer names the dialogs to watch (D-194 item 2).
func (c *Client) SyncTelegramWatches(ctx context.Context, reports []orchv1.TelegramWatchReport) (orchv1.TelegramWatchList, error) {
	req := orchv1.TelegramWatchSync{Header: wire.V1(), Reports: reports}
	if req.Reports == nil {
		req.Reports = []orchv1.TelegramWatchReport{}
	}
	var out orchv1.TelegramWatchList
	if err := c.http.Post(ctx, orchv1.TelegramWatchHostPath(c.hostID), hostv1.RouteClass, req, &out); err != nil {
		return orchv1.TelegramWatchList{}, fmt.Errorf("sync telegram dialogs: %w", err)
	}
	return out, nil
}
