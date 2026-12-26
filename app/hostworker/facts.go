package hostworker

import (
	"context"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func factsWeb(executor string) string {
	switch executor {
	case "codex", "claude", "deepseek":
		return producttools.WebSearchAndPages
	default:
		return producttools.WebPagesOnly
	}
}

func (w *Worker) facts(ctx context.Context, env ports.Envelope, turn *ports.Turn) (ports.FactsSession, error) {
	if env.Tools != producttools.FactsPolicy {
		return nil, nil
	}
	factory, ok := w.cfg.ToolServers.(ports.FactsServerFactory)
	if !ok || w.cfg.ReadPage == nil {
		return nil, orch.ErrInvalid
	}
	server, err := factory.StartFacts(ctx, w.cfg.ReadPage)
	if err != nil {
		return nil, err
	}
	if server == nil {
		return nil, orch.ErrInvalid
	}
	if server.Address() == "" || server.Token() == "" {
		_ = server.Close()
		return nil, orch.ErrInvalid
	}
	turn.Tools = producttools.FactsPolicy
	turn.RichCheckAddress, turn.RichCheckToken = server.Address(), server.Token()
	if factsWeb(env.Executor) == producttools.WebSearchAndPages {
		turn.SystemPrompt += "\nOn this run you can search the public web and read pages with read_page and cite."
	} else {
		turn.SystemPrompt += "\nOn this run there is no web search. You can read a page you have an address of with read_page and cite."
	}
	return server, nil
}
