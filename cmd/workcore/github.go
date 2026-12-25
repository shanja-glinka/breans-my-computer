package main

import (
	"context"
	"fmt"
	"net/url"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/githubv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

type githubClient struct {
	client *machinehttp.Client
	host   string
}

func (c *githubClient) ReadGitHub(ctx context.Context, body workbridgev1.GitHubReadBody) (string, error) {
	path := fmt.Sprintf(workbridgev1.HostGitHubReadPathFormat, url.PathEscape(c.host))
	in := workbridgev1.HostGitHubReadRequest{Header: wire.V1(), GitHubReadBody: body}
	var out githubv1.Response
	if err := c.client.Post(ctx, path, hostv1.RouteClass, in, &out); err != nil {
		return "", err
	}
	return out.Text, nil
}
