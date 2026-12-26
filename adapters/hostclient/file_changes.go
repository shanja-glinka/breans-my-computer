package hostclient

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

var _ hostworker.FileChangeSink = (*Client)(nil)

// SyncFileChanges sends the journal's public view on the computer's signed route.
func (c *Client) SyncFileChanges(ctx context.Context, in orchv1.FileChangeSync) (orchv1.FileChangeAnswer, error) {
	if err := in.Validate(); err != nil {
		return orchv1.FileChangeAnswer{}, err
	}
	var out orchv1.FileChangeAnswer
	if err := c.http.Post(ctx, orchv1.FileChangesHostPath(c.hostID), hostv1.RouteClass, in, &out); err != nil {
		return orchv1.FileChangeAnswer{}, translate(err)
	}
	return out, nil
}
