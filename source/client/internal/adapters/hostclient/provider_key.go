package hostclient

import (
	"context"
	"errors"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
)

var _ ports.ProviderKeySource = (*Client)(nil)

// ProviderKey implements ports.ProviderKeySource: the own provider key of a
// held dispatched attempt, over this host's signed Orchestrator channel. The
// client keeps no copy; errors never contain the answer.
func (c *Client) ProviderKey(ctx context.Context, attemptID string, fence int64) (ports.ProviderKey, error) {
	var out hostv1.ProviderKeyResponse
	if err := c.http.Post(ctx, hostv1.ProviderKeyPath(attemptID), hostv1.RouteClass, hostv1.FenceRequest{Header: wire.V1(), Fence: fence}, &out); err != nil {
		return ports.ProviderKey{}, translate(err)
	}
	if out.Provider == "" || out.Secret == "" {
		return ports.ProviderKey{}, errors.New("own provider key unavailable")
	}
	return ports.ProviderKey{Provider: out.Provider, Secret: out.Secret}, nil
}
