package main

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/servicev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

type serviceClient struct {
	client *machinehttp.Client
	host   string
}

// ReadService signs each poll of the same selection and stops when the calling attempt leaves.
func (c *serviceClient) ReadService(ctx context.Context, body workbridgev1.ServiceReadBody) (servicev1.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	path := fmt.Sprintf(workbridgev1.HostServiceReadPathFormat, url.PathEscape(c.host))
	in := workbridgev1.HostServiceReadRequest{Header: wire.V1(), ServiceReadBody: body}
	for {
		var out servicev1.Response
		if err := c.client.PostWithin(ctx, path, hostv1.RouteClass, time.Minute, in, &out); err != nil {
			return servicev1.Response{}, err
		}
		if !out.Working {
			return out, nil
		}
		select {
		case <-ctx.Done():
			return servicev1.Response{}, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
