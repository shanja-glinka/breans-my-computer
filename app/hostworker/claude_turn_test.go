package hostworker_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// recordingSync records the copies the host asks the launcher to write.
type recordingSync struct {
	mu    sync.Mutex
	calls []syncCall
}

type syncCall struct {
	root, cli, principal string
	oauth                []byte
}

func (s *recordingSync) CredentialSync(_ context.Context, root, cli, principal string, oauth []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, syncCall{root, cli, principal, oauth})
	return nil
}

// claudeTurnCLI is the recording CLI under the name of the Claude executor.
type claudeTurnCLI struct{ *turnCLI }

func (c claudeTurnCLI) Probe(ctx context.Context) (ports.Capabilities, error) {
	caps, err := c.turnCLI.Probe(ctx)
	caps.Executor = "claude"
	return caps, err
}

// claudeEnvelope is the test envelope of a Claude turn of the principal h-claude.
func claudeEnvelope() ports.Envelope {
	env := envelope()
	env.Executor, env.PrincipalID = "claude", "h-claude"
	route := *env.SelectedRoute
	route.PrincipalID, route.Provider, route.Executor = "h-claude", "claude", "claude"
	env.SelectedRoute = &route
	authority := *env.Authority
	authority.AllowedRoutes = []orch.ProviderRoute{route}
	env.Authority = &authority
	return env
}

// claudeHost builds a worker for a Claude principal on a shared host: the login bind, a host
// login whose access token lasts the given time, and the registry that seeds session copies.
func claudeHost(t *testing.T, logins *boundLogins, binding *fakeBinding, tokenLasts time.Duration) (*hostworker.Worker, *link, claudeTurnCLI, *recordingSync, string) {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	file, err := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{"accessToken": "acc", "refreshToken": "ref-secret", "refreshTokenExpiresAt": 1, "expiresAt": time.Now().Add(tokenLasts).UnixMilli(), "scopes": []string{"user:inference"}}})
	if err != nil {
		t.Fatal(err)
	}
	syncer := &recordingSync{}
	copies := &hostworker.ClaudeCopies{Sync: syncer, Login: stubClaudeLogin{file: file}, Log: log}
	credentials := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"h-claude": {}}, nil, logins, log).WithLoginBinding(binding).WithVerifyPause(time.Millisecond).WithClaudeCopies(copies)
	l := &link{}
	executor := claudeTurnCLI{&turnCLI{inner: &cli{l: l, digest: "x"}}}
	state := t.TempDir()
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: state, Journal: journal(t), Executors: map[string]ports.CLIExecutor{"claude": executor}, Backoff: 1,
		Principals:  []ports.PrincipalInfo{{ID: "h-claude", Provider: "claude", AuthMode: "cli_login", Executors: []string{"claude"}}},
		Credentials: credentials, Now: func() time.Time { return time.Unix(0, generation) },
	}, log)
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	return w, l, executor, syncer, state
}

// B2b-2: a Claude turn on a shared host runs bound to its login (LoginBind claude) in the session
// home with a CLI folder of its own attempt; the folder is made and seeded, then it gets the
// session copy of the host login without the refresh token; the principal's folder is never the
// turn's home, and the attempt folder is removed after the turn.
func TestClaudeTurnRunsBoundWithACopyWithoutTheRefreshToken(t *testing.T) {
	t.Parallel()
	logins, binding := newBoundLogins(""), &fakeBinding{}
	w, l, executor, syncer, state := claudeHost(t, logins, binding, 3*time.Hour)
	w.Handle(context.Background(), claudeEnvelope())
	executor.mu.Lock()
	turn, seen, cliOK := executor.turn, executor.seen, executor.cliOK
	executor.mu.Unlock()
	if !seen || turn.LoginBind != "claude" || turn.Principal != "h-claude" || turn.CredentialHome != "" {
		t.Fatalf("turn %+v", turn)
	}
	root := filepath.Join(state, "sessions", "a1")
	if turn.Home != filepath.Join(root, "home") || turn.Journal != filepath.Join(root, "journal") {
		t.Fatalf("home %q journal %q", turn.Home, turn.Journal)
	}
	if want := filepath.Join(root, "attempts") + string(filepath.Separator); !strings.HasPrefix(turn.CLIHome, want) || filepath.Base(turn.CLIHome) != "cli" {
		t.Fatalf("CLI folder %q", turn.CLIHome)
	}
	if !cliOK || len(logins.seeded) != 1 || logins.seeded[0].executor != "claude" || logins.seeded[0].path != turn.CLIHome || len(logins.seeded[0].trusted) != 1 || logins.seeded[0].trusted[0] != turn.Workdir {
		t.Fatalf("seed %+v (CLI folder existed during the run: %v)", logins.seeded, cliOK)
	}
	if len(syncer.calls) != 1 {
		t.Fatalf("the copy is written once, through the launcher: %+v", syncer.calls)
	}
	call := syncer.calls[0]
	if call.root != root || call.cli != turn.CLIHome || call.principal != "h-claude" {
		t.Fatalf("copy target %+v", call)
	}
	var copied struct {
		OAuth map[string]json.RawMessage `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(call.oauth, &copied); err != nil || string(copied.OAuth["accessToken"]) != `"acc"` {
		t.Fatalf("copy %s: %v", call.oauth, err)
	}
	for _, key := range []string{"refreshToken", "refreshTokenExpiresAt"} {
		if _, has := copied.OAuth[key]; has || strings.Contains(string(call.oauth), key) || strings.Contains(string(call.oauth), "ref-secret") {
			t.Fatalf("the copy must lack the key %s altogether: %s", key, call.oauth)
		}
	}
	if got := kinds(l); got[len(got)-1] != "receipt:result" {
		t.Fatalf("turn did not reach its result: %v", got)
	}
	if _, err := os.Stat(filepath.Dir(turn.CLIHome)); !os.IsNotExist(err) {
		t.Fatalf("the attempt folder must be removed after the turn: %v", err)
	}
	// A turn is seeded once and not tracked: no live folder stays in the registry.
	if len(binding.cleaned) != 1 {
		t.Fatalf("the attempt root is removed through the launcher once: %v", binding.cleaned)
	}
}

// A session binding keeps the journal of a Claude run (projects/) and loses the attempt folder with
// the copy of the login.
func TestClaudeSessionTurnKeepsItsProjectsJournalAndLosesTheAttemptFolder(t *testing.T) {
	t.Parallel()
	logins, binding := newBoundLogins(""), &fakeBinding{}
	w, _, executor, _, _ := claudeHost(t, logins, binding, 3*time.Hour)
	env := claudeEnvelope()
	env.Session = &ports.EnvelopeSession{BindingID: "binding-1"}
	w.Handle(context.Background(), env)
	executor.mu.Lock()
	turn := executor.turn
	executor.mu.Unlock()
	if _, err := os.Stat(filepath.Dir(turn.CLIHome)); !os.IsNotExist(err) {
		t.Fatalf("the attempt folder must be removed: %v", err)
	}
	if info, err := os.Stat(filepath.Join(turn.Journal, "projects")); err != nil || !info.IsDir() {
		t.Fatalf("journal projects: %v", err)
	}
}

// A launch whose access token cannot outlive the turn plus the CLI's own window is refused with a
// repeatable reason, and a principal without a login reads "not signed in"; neither starts the CLI or
// writes a copy.
func TestClaudeTurnRefusesAShortTokenAndAMissingLogin(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		version string
		lasts   time.Duration
		reason  string
	}{
		"token too short": {version: "v1", lasts: 4 * time.Minute, reason: "credential_token_short"},
		"no login":        {version: "", lasts: 3 * time.Hour, reason: "credential_missing"},
	} {
		logins, binding := newBoundLogins(""), &fakeBinding{}
		logins.version = tc.version
		w, l, executor, syncer, _ := claudeHost(t, logins, binding, tc.lasts)
		w.Handle(context.Background(), claudeEnvelope())
		executor.mu.Lock()
		seen := executor.seen
		executor.mu.Unlock()
		got := kinds(l)
		if got[len(got)-1] != "receipt:no_send" || !strings.Contains(string(l.receipts[0].Body), tc.reason) || seen || len(syncer.calls) != 0 {
			t.Errorf("%s: calls %v body %s seen=%v copies=%d", name, got, l.receipts[0].Body, seen, len(syncer.calls))
		}
	}
}
