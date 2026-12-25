package hostworker_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// richTurnCLI records the turn the worker hands to the executor.
type richTurnCLI struct {
	*cli
	mu   sync.Mutex
	turn ports.Turn
}

func (c *richTurnCLI) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.mu.Lock()
	c.turn = turn
	c.mu.Unlock()
	return c.cli.Run(ctx, turn, events)
}

// richCheckFactory is a tool server factory that offers the rich_check mode and counts what it starts.
type richCheckFactory struct {
	mu            sync.Mutex
	catalog, rich int
	closed        int
}

func (f *richCheckFactory) Start(context.Context, func(context.Context, producttools.Call) (producttools.Result, error)) (ports.ToolSession, error) {
	f.mu.Lock()
	f.catalog++
	f.mu.Unlock()
	return toolSessionStub{}, nil
}

func (f *richCheckFactory) StartRichCheck(context.Context) (ports.ToolSession, error) {
	f.mu.Lock()
	f.rich++
	f.mu.Unlock()
	return &countedSession{f: f}, nil
}

type countedSession struct{ f *richCheckFactory }

func (*countedSession) Address() string { return "http://127.0.0.1:7/mcp" }
func (*countedSession) Token() string   { return "rich-token" }
func (s *countedSession) Close() error {
	s.f.mu.Lock()
	s.f.closed++
	s.f.mu.Unlock()
	return nil
}

func richCheckWorker(t *testing.T, servers ports.ToolServerFactory) (*hostworker.Worker, *richTurnCLI, *link) {
	t.Helper()
	base := &link{}
	executor := &richTurnCLI{cli: &cli{l: base, digest: "x"}}
	w := hostworker.New(base, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), ToolServers: servers,
		Executors:   map[string]ports.CLIExecutor{"codex": executor},
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	return w, executor, base
}

// TestRichCheckPolicyStartsOnlyTheCheckServer pins D-183 item 5 for a turn of the rich-check policy (the pool-setup cooperator, the
// role author, the reviewer of Work): the host starts the server of the one tool, hands its address to the executor, starts no
// product catalogue, and closes the server when the turn ends.
func TestRichCheckPolicyStartsOnlyTheCheckServer(t *testing.T) {
	t.Parallel()
	servers := &richCheckFactory{}
	w, executor, _ := richCheckWorker(t, servers)
	env := envelope()
	env.Tools = producttools.RichCheckPolicy
	w.Handle(context.Background(), env)
	executor.mu.Lock()
	turn := executor.turn
	executor.mu.Unlock()
	if servers.rich != 1 || servers.catalog != 0 || servers.closed != 1 {
		t.Fatalf("started check %d, catalogue %d, closed %d; want 1, 0, 1", servers.rich, servers.catalog, servers.closed)
	}
	if turn.RichCheckAddress != "http://127.0.0.1:7/mcp" || turn.RichCheckToken != "rich-token" {
		t.Fatalf("the executor did not get the check server: %q %q", turn.RichCheckAddress, turn.RichCheckToken)
	}
	if turn.Tools == producttools.Catalog || turn.MCPAddress != "" || turn.MCPToken != "" || turn.NativeTools {
		t.Fatalf("the turn carries a product catalogue: tools %q, address %q, native %v", turn.Tools, turn.MCPAddress, turn.NativeTools)
	}
}

// TestOrdinaryTurnsStartNoCheckServer pins that the other policies are unchanged: none starts no server, the catalogue starts its own
// and never the check server.
func TestOrdinaryTurnsStartNoCheckServer(t *testing.T) {
	t.Parallel()
	for _, tools := range []string{"none", producttools.Catalog} {
		servers := &richCheckFactory{}
		base := &link{}
		l := &toolEnabledLink{link: base}
		executor := &richTurnCLI{cli: &cli{l: base, digest: "x"}}
		w := hostworker.New(l, hostworker.Config{
			HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), ToolServers: servers,
			Executors:   map[string]ports.CLIExecutor{"codex": executor},
			Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
			Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
		}, slog.New(slog.DiscardHandler))
		if err := w.Register(context.Background()); err != nil {
			t.Fatal(err)
		}
		env := envelope()
		env.Tools = tools
		w.Handle(context.Background(), env)
		executor.mu.Lock()
		turn := executor.turn
		executor.mu.Unlock()
		wantCatalog := 0
		if tools == producttools.Catalog {
			wantCatalog = 1
		}
		if servers.rich != 0 || servers.catalog != wantCatalog || turn.RichCheckAddress != "" || turn.RichCheckToken != "" {
			t.Fatalf("%s: check servers %d, catalogue servers %d, turn %q", tools, servers.rich, servers.catalog, turn.RichCheckAddress)
		}
	}
}

// TestRichCheckPolicyWithoutAServerModeIsRefusedUnsent pins the fail-closed side: a host whose factory cannot serve the mode refuses
// the turn before the CLI is spawned, so a prompt that names the tool never runs without it.
func TestRichCheckPolicyWithoutAServerModeIsRefusedUnsent(t *testing.T) {
	t.Parallel()
	w, executor, base := richCheckWorker(t, toolServerFactoryStub{})
	env := envelope()
	env.Tools = producttools.RichCheckPolicy
	w.Handle(context.Background(), env)
	if slices.Contains(kinds(base), "spawn") {
		t.Fatalf("a turn without its check server was spawned: %v", kinds(base))
	}
	executor.mu.Lock()
	defer executor.mu.Unlock()
	if executor.turn.RichCheckAddress != "" {
		t.Fatal("the executor got an address no server serves")
	}
	if len(base.receipts) != 1 || base.receipts[0].Kind != orch.ReceiptNoSend {
		t.Fatalf("terminal receipt=%+v, want one no_send", base.receipts)
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(base.receipts[0].Body, &body); err != nil || body.Code != "product_tools_unavailable" {
		t.Fatalf("code %q, error %v; want product_tools_unavailable", body.Code, err)
	}
}
