package hostclient

import (
	"context"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// AssistantRelay sends one representative action of this host to Orchestrator, which relays it to Messenger (IMPL-083 phase 4 L6). The
// answer is returned only when it matches the action; an answer for another action is workleasev1.ErrInvalid, never an ok. A refused
// route is the wire error of the call. The caller reads the outcome of a returned answer.
func (c *Client) AssistantRelay(ctx context.Context, in workconvv1.AssistantRelayRequest) (workconvv1.AssistantRelayResponse, error) {
	var out workconvv1.AssistantRelayResponse
	if in.Validate() != nil {
		return out, workleasev1.ErrInvalid
	}
	path := fmt.Sprintf(workconvv1.HostAssistantActPathFormat, c.hostID)
	if err := c.http.Post(ctx, path, hostv1.RouteClass, in, &out); err != nil {
		return workconvv1.AssistantRelayResponse{}, err
	}
	if !out.Matches(in) {
		return workconvv1.AssistantRelayResponse{}, workleasev1.ErrInvalid
	}
	return out, nil
}
