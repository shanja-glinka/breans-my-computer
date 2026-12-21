package hostclient

import (
	"context"
	"encoding/json"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/providerwire"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
)

// ProductTool reads through the private signed assignment proxy.
func (c *Client) ProductTool(ctx context.Context, id string, fence int64, call producttools.Call) (producttools.Result, error) {
	var out toolv1.Response
	transport, ok := c.http.(interface {
		PostBytes(context.Context, string, string, any, int64) ([]byte, string, error)
	})
	if !ok {
		return producttools.Result{}, producttools.ErrUnsupported
	}
	raw, _, err := transport.PostBytes(ctx, toolv1.HostPath, hostv1.RouteClass, toolv1.HostRequest{Header: wire.V1(), AttemptID: id, Fence: fence, Call: providerwire.ToolCall(call)}, 16<<20)
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err == nil {
		err = wire.CheckVersion(out.V)
	}
	return providerwire.ToolResultFrom(out.Result), translate(err)
}
