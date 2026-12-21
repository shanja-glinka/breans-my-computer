package hostclient

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

// ComputerHelp signals under the host-held live attempt/input; no product identity is taken from the model.
func (c *Client) ComputerHelp(ctx context.Context, in personalv1.HelpHostRequest) (personalv1.HelpRaiseResponse, error) {
	var out personalv1.HelpRaiseResponse
	err := c.http.Post(ctx, personalv1.HelpHostPath, hostv1.RouteClass, in, &out)
	return out, translate(err)
}
