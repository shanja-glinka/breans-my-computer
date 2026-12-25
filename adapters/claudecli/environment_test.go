package claudecli_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
)

type environmentRunner struct{ process ports.Process }

func (r *environmentRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/claude"}, nil
}

func (r *environmentRunner) Run(_ context.Context, process ports.Process) ([]byte, error) {
	r.process = process
	return []byte(`{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s"}`), nil
}

func TestTurnEnvironmentNormalizesWorkerAndAdapterBase(t *testing.T) {
	t.Parallel()
	base := []string{"PATH=/usr/bin", "LANG=C.UTF-8", "LANG=C.UTF-8", "HOME=/base", "CLAUDE_CONFIG_DIR=/old"}
	turnEnv := append(slices.Clone(base), "HOME=/turn")
	before := slices.Clone(turnEnv)
	runner := &environmentRunner{}
	executor := claudecli.New(claudecli.Config{Bin: "claude", Runner: runner, Env: base, ConfigDir: "/principal"})
	_, err := executor.Run(t.Context(), ports.Turn{Env: turnEnv, Home: "/turn", UserPrompt: "hi"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"PATH=/usr/bin", "LANG=C.UTF-8", "HOME=/base", "CLAUDE_CONFIG_DIR=/principal"}
	if !slices.Equal(runner.process.Env, want) || !slices.Equal(turnEnv, before) {
		t.Fatalf("turn environment %q; want unique last-wins %q", runner.process.Env, want)
	}
}

func TestSelectedCredentialLeaseOverridesPersistentAndWorkspaceHomes(t *testing.T) {
	runner := &environmentRunner{}
	executor := claudecli.New(claudecli.Config{Bin: "claude", Runner: runner, ConfigDir: "/old-persistent", Env: []string{"PATH=/usr/bin", "HOME=/old", "CLAUDE_CONFIG_DIR=/other"}})
	_, err := executor.Run(t.Context(), ports.Turn{Home: "/workspace-home", CredentialHome: "/private-selected-lease", UserPrompt: "hi"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range runner.process.Env {
		if entry == "HOME=/old" || entry == "CLAUDE_CONFIG_DIR=/other" || entry == "CLAUDE_CONFIG_DIR=/old-persistent" {
			t.Fatalf("foreign auth home inherited: %s", entry)
		}
	}
	if !slices.Contains(runner.process.Env, "HOME=/private-selected-lease") || !slices.Contains(runner.process.Env, "CLAUDE_CONFIG_DIR=/private-selected-lease") {
		t.Fatal("exact lease not selected")
	}
}

func TestOwnKeyReachesOnlyItsTurnProcess(t *testing.T) {
	t.Parallel()
	const key = "sk-ant-synthetic-own-key-0001"
	runner := &environmentRunner{}
	executor := claudecli.New(claudecli.Config{Bin: "claude", Runner: runner, ConfigDir: "/principal-login", Env: []string{"PATH=/usr/bin", "CLAUDE_CODE_OAUTH_TOKEN=deployment", "ANTHROPIC_API_KEY=sk-ant-deployment"}})
	if _, err := executor.Run(t.Context(), ports.Turn{Home: "/turn-home", ProviderAPIKey: key, UserPrompt: "hi"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ANTHROPIC_API_KEY=" + key, "CLAUDE_CONFIG_DIR=/turn-home/.claude"} {
		if !slices.Contains(runner.process.Env, want) {
			t.Fatalf("own-key turn environment lacks %q", want)
		}
	}
	for _, kv := range runner.process.Env {
		if strings.HasPrefix(kv, "CLAUDE_CODE_OAUTH_TOKEN=") || kv == "CLAUDE_CONFIG_DIR=/principal-login" {
			t.Fatalf("own-key turn kept another credential: %s", kv)
		}
	}
	if slices.Contains(runner.process.Argv, key) || strings.Contains(string(runner.process.Stdin), key) {
		t.Fatal("own key must not reach argv or the prompt")
	}
	if _, err := executor.Run(t.Context(), ports.Turn{Home: "/next-turn", UserPrompt: "hi"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, kv := range runner.process.Env {
		if strings.Contains(kv, key) {
			t.Fatalf("own key leaked into the next turn: %s", kv)
		}
	}
}

// A login-bound Claude turn runs in its session home with the attempt's CLI folder, never in the
// principal's folder, with the env scrub on and the project journal kept between turns.
func TestLoginBoundTurnUsesSessionHomeAndCLIFolder(t *testing.T) {
	t.Parallel()
	runner := &environmentRunner{}
	executor := claudecli.New(claudecli.Config{Bin: "claude", Runner: runner, Env: []string{"PATH=/usr/bin"}, ConfigDir: "/principal"})
	turn := ports.Turn{Workdir: "/s/r/work", Home: "/s/r/home", CredentialHome: "/principal", Principal: "p", LoginBind: "claude", CLIHome: "/s/r/attempts/t/cli", Journal: "/s/r/journal", UserPrompt: "hi"}
	if _, err := executor.Run(context.Background(), turn, nil); err != nil {
		t.Fatal(err)
	}
	env := strings.Join(runner.process.Env, "\n")
	for _, want := range []string{"HOME=/s/r/home", "CLAUDE_CONFIG_DIR=/s/r/attempts/t/cli", "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1"} {
		if !strings.Contains(env, want) {
			t.Fatalf("missing %s in %v", want, runner.process.Env)
		}
	}
	if strings.Contains(env, "/principal") {
		t.Fatalf("the principal folder must not be used: %v", runner.process.Env)
	}
	if runner.process.LoginBind != "claude" || runner.process.Principal != "p" || !slices.Equal(runner.process.Journals, []string{"/s/r/journal/projects"}) {
		t.Fatalf("process: %+v", runner.process)
	}
}
