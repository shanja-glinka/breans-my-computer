package hostworker

import (
	"context"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// richCheck serves the one tool of a turn whose envelope policy is [producttools.RichCheckPolicy] (the pool-setup cooperator, the
// role author, the reviewer of Work; D-183 item 5): a loopback listener of its own, attempt-owned, that offers rich_check and no
// product read. It returns nil for every other turn. A host whose server factory cannot start the mode refuses the turn
// unsent (orch.ErrInvalid), so the turn never runs without the tool its prompt names.
func (w *Worker) richCheck(ctx context.Context, env ports.Envelope, turn *ports.Turn) (ports.ToolSession, error) {
	if env.Tools != producttools.RichCheckPolicy {
		return nil, nil
	}
	factory, ok := w.cfg.ToolServers.(ports.RichCheckServerFactory)
	if !ok {
		return nil, orch.ErrInvalid
	}
	server, err := factory.StartRichCheck(ctx)
	if err != nil {
		return nil, err
	}
	turn.RichCheckAddress, turn.RichCheckToken = server.Address(), server.Token()
	return server, nil
}
