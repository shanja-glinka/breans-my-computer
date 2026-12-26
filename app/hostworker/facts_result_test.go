package hostworker_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

type factsCLI struct {
	cli
	search bool
	facts  bool
}

func (*factsCLI) ReportsWebSearch() {}

func (c *factsCLI) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	if c.search {
		events <- ports.TurnEvent{Type: "web_search", Body: json.RawMessage(`{"query":"private"}`)}
	}
	r, err := c.cli.Run(ctx, turn, events)
	if c.facts {
		r.Facts = &producttools.FactsReport{Web: "private"}
	}
	return r, err
}

type (
	factsServers  struct{ toolServerFactoryStub }
	factsListener struct{ toolSessionStub }
)

func (factsServers) StartFacts(context.Context, func(context.Context, string) (string, string, string, error)) (ports.FactsSession, error) {
	return factsListener{}, nil
}

func (factsListener) Report() producttools.FactsReport {
	return producttools.FactsReport{}
}

// TestFactsReceiptIsOwnedByTheHost checks that neither the query nor provider-supplied evidence reaches the journal.
func TestFactsReceiptIsOwnedByTheHost(t *testing.T) {
	for _, tc := range []struct{ search, facts bool }{
		{false, true}, {true, true}, {false, false}, {true, false},
	} {
		l := &link{}
		c := &factsCLI{l: l, digest: "x", search: tc.search, facts: tc.facts}
		w := hostworker.New(l, hostworker.Config{
			HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": c},
			Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
			Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
			ToolServers: factsServers{}, ReadPage: func(context.Context, string) (string, string, string, error) { return "", "", "", nil },
		}, slog.New(slog.DiscardHandler))
		if err := w.Register(t.Context()); err != nil {
			t.Fatal(err)
		}
		env := envelope()
		if tc.facts {
			env.Tools = producttools.FactsPolicy
		}
		w.Handle(t.Context(), env)
		var result ports.TurnResult
		for _, r := range l.receipts {
			if (tc.facts && r.Kind == orch.ReceiptProgress) || strings.Contains(string(r.Body), "private") {
				t.Fatal("foreign content reached the journal")
			}
			if r.Kind == orch.ReceiptResult {
				if err := json.Unmarshal(r.Body, &result); err != nil {
					t.Fatal(err)
				}
			}
		}
		if result.Output == nil || result.WebChecked != tc.search || (result.Facts != nil) != tc.facts {
			t.Fatalf("turn = %+v, calls = %v, web checked = %t, report = %+v", tc, kinds(l), result.WebChecked, result.Facts)
		}
		if tc.facts && (result.Facts.Web != producttools.WebSearchAndPages || result.Facts.Foreign != tc.search) {
			t.Fatalf("turn = %+v, report = %+v", tc, result.Facts)
		}
	}
}
