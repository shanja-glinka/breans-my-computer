package hostworker_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// homeCLI records the CLI home each turn was given, then runs the synthetic CLI.
type homeCLI struct {
	inner *cli
	mu    sync.Mutex
	home  string
}

func (c *homeCLI) Probe(ctx context.Context) (ports.Capabilities, error) {
	return c.inner.Probe(ctx)
}

func (c *homeCLI) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.mu.Lock()
	c.home = turn.CredentialHome
	c.mu.Unlock()
	return c.inner.Run(ctx, turn, events)
}

// fixedLogins is an in-memory login store for one principal: its folder path and
// its active version. The real folder store is tested in adapters/loginfolder.
type fixedLogins struct {
	home    string
	version string
}

func (f fixedLogins) Principals() []string { return []string{"h-codex"} }
func (f fixedLogins) Home(context.Context, string) (string, error) {
	return f.home, nil
}
func (f fixedLogins) Version(context.Context, string) (string, error) { return f.version, nil }
func (fixedLogins) NeedsMigration(context.Context, string) (bool, error) {
	return false, nil
}

func (fixedLogins) NewCandidate(context.Context, string) (home, version string, err error) {
	return "", "", errors.New("fixed logins take no candidate")
}

func (fixedLogins) Activate(context.Context, string, string) (bool, error) {
	return false, errors.New("fixed logins never activate")
}
func (fixedLogins) Discard(context.Context, string, string) error { return nil }
func (fixedLogins) Migrate(context.Context, string, string, map[string][]byte) (bool, error) {
	return false, nil
}
func (fixedLogins) Share(context.Context, string) (func(), error) { return func() {}, nil }
func (fixedLogins) Hold(context.Context, string, []string) error  { return nil }
func (fixedLogins) Held(context.Context, string) (turns []string, held bool, err error) {
	return nil, false, nil
}
func (fixedLogins) ClearHold(context.Context, string, []string) error { return nil }

// A turn of a shared host runs with its principal's login folder as its CLI home and
// takes no lease: the turn reaches its result without any seal step.
func TestTurnRunsInThePrincipalsLoginFolder(t *testing.T) {
	t.Parallel()
	const folder = "/fake/principals/h-codex"
	credentials := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"h-codex": {}}, nil, fixedLogins{home: folder, version: "v1"}, slog.New(slog.DiscardHandler))
	l := &link{}
	executor := &homeCLI{inner: &cli{l: l, digest: "x"}}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": executor}, Backoff: 1,
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials, Now: func() time.Time { return time.Unix(0, generation) },
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.Handle(context.Background(), envelope())
	executor.mu.Lock()
	home := executor.home
	executor.mu.Unlock()
	if home != folder {
		t.Fatalf("turn CLI home %q, want the principal's login folder", home)
	}
	if got := kinds(l); got[len(got)-1] != "receipt:result" {
		t.Fatalf("turn did not reach its result: %v", got)
	}
}

// ownLoginStore is a personal computer's own login: it announces a version and
// has no login folder.
type ownLoginStore struct{}

func (ownLoginStore) Version(context.Context, string) (string, error) { return "v1", nil }

// A personal computer keeps its own-login behavior (D-92 item 9): its turns run with
// the owner's CLI login, so the credential handle has no login folder and the turn
// still reaches its result.
func TestPersonalTurnRunsOnTheOwnLoginWithoutAFolder(t *testing.T) {
	t.Parallel()
	credentials := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"h-codex": {}}, ownLoginStore{}, nil, slog.New(slog.DiscardHandler))
	l := &link{}
	executor := &homeCLI{inner: &cli{l: l, digest: "x"}}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": executor}, Backoff: 1,
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials, Now: func() time.Time { return time.Unix(0, generation) },
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.Handle(context.Background(), envelope())
	executor.mu.Lock()
	home := executor.home
	executor.mu.Unlock()
	if home != "" {
		t.Fatalf("own-login turn got a login folder %q", home)
	}
	if got := kinds(l); got[len(got)-1] != "receipt:result" {
		t.Fatalf("own-login turn did not reach its result: %v", got)
	}
}

// runClaudeTurn runs one Claude turn on a worker with credentials and returns the executor and
// the link.
func runClaudeTurn(t *testing.T, credentials *hostworker.Credentials) (claudeTurnCLI, *link) {
	t.Helper()
	l := &link{}
	executor := claudeTurnCLI{&turnCLI{inner: &cli{l: l, digest: "x"}}}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"claude": executor}, Backoff: 1,
		Principals:  []ports.PrincipalInfo{{ID: "h-claude", Provider: "claude", AuthMode: "cli_login", Executors: []string{"claude"}}},
		Credentials: credentials, Now: func() time.Time { return time.Unix(0, generation) },
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.Handle(context.Background(), claudeEnvelope())
	return executor, l
}

// A personal computer's Claude turn keeps the owner's own login (B2b-2 fix 1): there is no folder,
// no bind and no copy, and the turn reaches the executor with an empty credential home.
func TestPersonalClaudeTurnRunsOnTheOwnLogin(t *testing.T) {
	t.Parallel()
	credentials := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"h-claude": {}}, ownLoginStore{}, nil, slog.New(slog.DiscardHandler))
	executor, l := runClaudeTurn(t, credentials)
	executor.mu.Lock()
	turn, seen := executor.turn, executor.seen
	executor.mu.Unlock()
	if !seen || turn.CredentialHome != "" || turn.CLIHome != "" || turn.LoginBind != "" {
		t.Fatalf("own-login Claude turn %+v (reached the executor: %v)", turn, seen)
	}
	if got := kinds(l); got[len(got)-1] != "receipt:result" {
		t.Fatalf("own-login Claude turn did not reach its result: %v", got)
	}
}

// A shared host's Claude turn without the launcher's bind never runs in the principal's folder:
// the host-held login is not a unit's, so the turn is refused before the executor.
func TestSharedClaudeTurnWithoutABindIsRefused(t *testing.T) {
	t.Parallel()
	credentials := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"h-claude": {}}, nil, fixedLogins{home: "/fake/principals/h-claude", version: "v1"}, slog.New(slog.DiscardHandler))
	executor, l := runClaudeTurn(t, credentials)
	executor.mu.Lock()
	seen := executor.seen
	executor.mu.Unlock()
	if got := kinds(l); seen || got[len(got)-1] != "receipt:no_send" || !strings.Contains(string(l.receipts[0].Body), "credential_home_unavailable") {
		t.Fatalf("a Claude turn without a bind: calls %v, reached the executor %v", got, seen)
	}
}
