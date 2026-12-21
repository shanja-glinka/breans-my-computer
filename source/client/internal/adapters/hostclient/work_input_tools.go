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

// ProductWorkTool carries journal-derived input identity under host proof.
func (c *Client) ProductWorkTool(ctx context.Context, q producttools.WorkQuery) (producttools.Result, error) {
	t, ok := c.http.(interface {
		PostBytes(context.Context, string, string, any, int64) ([]byte, string, error)
	})
	if !ok {
		return producttools.Result{}, producttools.ErrUnsupported
	}
	raw, _, e := t.PostBytes(ctx, toolv1.WorkHostPath, hostv1.RouteClass, toolv1.WorkHostRequest{Header: wire.V1(), Query: providerwire.WorkQuery(q)}, 16<<20)
	var out toolv1.Response
	if e == nil {
		e = json.Unmarshal(raw, &out)
	}
	if e == nil {
		e = wire.CheckVersion(out.V)
	}
	return providerwire.ToolResultFrom(out.Result), translate(e)
}
