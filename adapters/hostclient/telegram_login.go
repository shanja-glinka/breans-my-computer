package hostclient

import (
	"context"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

var _ hostworker.TelegramLoginSink = (*Client)(nil)

// PushTelegramLogin implements [hostworker.TelegramLoginSink]: the state of one QR login goes to Orchestrator on the host's own route over the
// signed host channel, and the answer carries the password the owner gave for the login, if one waits (IMPL-084 phase 3 D6).
func (c *Client) PushTelegramLogin(ctx context.Context, in hostworker.TelegramLoginPush) (hostworker.TelegramLoginReply, error) {
	req := orchv1.TelegramLoginPush{Header: wire.V1()}
	req.LoginID, req.Phase, req.Code, req.Token, req.Hint = in.LoginID, in.Phase, in.Code, in.Token, in.Hint
	var out orchv1.TelegramLoginReply
	if err := c.http.Post(ctx, orchv1.TelegramLoginHostPath(c.hostID), hostv1.RouteClass, req, &out); err != nil {
		return hostworker.TelegramLoginReply{}, fmt.Errorf("push telegram login: %w", err)
	}
	return hostworker.TelegramLoginReply{Password: out.Password}, nil
}
