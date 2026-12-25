package hostworker_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

type keySource struct {
	key   ports.ProviderKey
	err   error
	calls []string
	l     *link
}

func (s *keySource) ProviderKey(_ context.Context, attemptID string, _ int64) (ports.ProviderKey, error) {
	s.l.log("reveal")
	s.calls = append(s.calls, attemptID)
	return s.key, s.err
}

type keyCLI struct {
	cli
	turn ports.Turn
}

func (c *keyCLI) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.turn = turn
	return c.cli.Run(ctx, turn, events)
}

func ownKeyEnvelope() ports.Envelope {
	env := envelope()
	route := *env.SelectedRoute
	route.ConnectionID, route.GrantID, route.PolicyID = wire.OwnKeyConnectionID("key-1"), "key-1", "own-key"
	env.SelectedRoute = &route
	env.Authority.AllowedRoutes = append(env.Authority.AllowedRoutes[:0:0], route)
	return env
}

func TestOwnKeyTurnGetsRevealedKeyInsteadOfPlatformLogin(t *testing.T) {
	t.Parallel()
	const secret = "sk-synthetic-own-key-0001"
	for name, tc := range map[string]struct {
		source *keySource
		spawn  bool
		code   string
	}{
		"revealed key reaches only the CLI turn": {source: &keySource{key: ports.ProviderKey{Provider: "openai", Secret: secret}}, spawn: true},
		"refused reveal is no_send":              {source: &keySource{err: errors.New("permit denied")}, code: "own_key_unavailable"},
		"host without key channel refuses":       {code: "own_key_unsupported"},
	} {
		l := &link{}
		c := &keyCLI{cli{l: l, digest: "x"}, ports.Turn{}}
		cfg := hostworker.Config{
			HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": c}, Backoff: time.Millisecond,
			Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
			Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
		}
		if tc.source != nil {
			tc.source.l = l
			cfg.ProviderKeys = tc.source
		}
		w := hostworker.New(l, cfg, slog.New(slog.DiscardHandler))
		if err := w.Register(context.Background()); err != nil {
			t.Fatal(err)
		}
		w.Handle(context.Background(), ownKeyEnvelope())
		calls := strings.Join(kinds(l), ",")
		if tc.spawn {
			if !strings.Contains(calls, "dispatching,reveal,spawn") || c.turn.ProviderAPIKey != secret || c.turn.CredentialHome != "" {
				t.Fatalf("%s: calls %s, credential home %q", name, calls, c.turn.CredentialHome)
			}
			for _, r := range l.receipts {
				if strings.Contains(string(r.Body), secret) {
					t.Fatalf("%s: receipt carries the key", name)
				}
			}
			continue
		}
		if strings.Contains(calls, "spawn") || len(l.receipts) != 1 || !strings.Contains(string(l.receipts[0].Body), tc.code) {
			t.Fatalf("%s: calls %s receipts %+v", name, calls, l.receipts)
		}
	}
}
