package codexcli

import (
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/codexhistory"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func boundTurn() ports.Turn {
	return ports.Turn{
		Mode: ports.TurnStart, Home: "/s/b/home", Workdir: "/s/b/work", Principal: "h-codex", LoginBind: "codex",
		CLIHome: "/s/b/attempts/abc/cli", Journal: "/s/b/journal", CredentialHome: "",
		Env: []string{"HOME=/s/b/home"},
	}
}

// The login-bound turn runs in the session home with the attempt's CLI folder: neither HOME nor
// CODEX_HOME is the principal folder, and the executor's own CodexHome does not apply.
func TestLoginBoundTurnUsesTheSessionHomeAndTheAttemptCLIFolder(t *testing.T) {
	t.Parallel()
	e := New(Config{CodexHome: "/p/h-codex", Env: []string{"PATH=/usr/bin"}})
	env := e.env(boundTurn())
	if !slices.Contains(env, "HOME=/s/b/home") || !slices.Contains(env, "CODEX_HOME=/s/b/attempts/abc/cli") {
		t.Fatalf("env %q", env)
	}
	for _, kv := range env {
		if strings.Contains(kv, "/p/h-codex") {
			t.Fatalf("the principal folder leaked into the environment: %q", env)
		}
	}
}

// The file credential store and the thread database in the binding's journal are pinned, and the
// history setting stays the last override of the product.
func TestLoginBoundTurnPinsTheFileStoreAndTheSQLiteHome(t *testing.T) {
	t.Parallel()
	args := Args(boundTurn(), "", nil)
	for _, want := range []string{`cli_auth_credentials_store="file"`, `sqlite_home="/s/b/journal/codex-state"`} {
		if i := slices.Index(args, want); i < 1 || args[i-1] != "-c" {
			t.Fatalf("args lack -c %s: %q", want, args)
		}
	}
	last := -1
	for i, a := range args {
		if a == codexhistory.Setting {
			last = i
		}
	}
	if last < 0 || slices.Index(args, `sqlite_home="/s/b/journal/codex-state"`) > last {
		t.Fatalf("history.persistence must come after the bind settings: %q", args)
	}
	plain := Args(ports.Turn{Mode: ports.TurnStart, Workdir: "/w"}, "", nil)
	if slices.Contains(plain, `cli_auth_credentials_store="file"`) {
		t.Fatalf("a turn without a bind keeps its settings: %q", plain)
	}
	if got := JournalMounts("/s/b/journal"); !slices.Equal(got, []string{"/s/b/journal/sessions"}) {
		t.Fatalf("journal mounts %q", got)
	}
}
