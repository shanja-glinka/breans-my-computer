package codexcli_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

type environmentRunner struct{ process ports.Process }

func (r *environmentRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/codex"}, nil
}

func (r *environmentRunner) Run(_ context.Context, process ports.Process) ([]byte, error) {
	r.process = process
	return []byte(`{"type":"turn.completed"}`), nil
}

func TestTurnEnvironmentNormalizesWorkerAndAdapterBase(t *testing.T) {
	t.Parallel()
	base := []string{"PATH=/usr/bin", "LANG=C.UTF-8", "LANG=C.UTF-8", "HOME=/base", "CODEX_HOME=/old"}
	turnEnv := append(slices.Clone(base), "HOME=/turn")
	before := slices.Clone(turnEnv)
	runner := &environmentRunner{}
	executor := codexcli.New(codexcli.Config{Bin: "codex", Runner: runner, Env: base, CodexHome: "/principal"})
	_, err := executor.Run(t.Context(), ports.Turn{Env: turnEnv, Home: "/turn", UserPrompt: "hi"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"PATH=/usr/bin", "LANG=C.UTF-8", "HOME=/base", "CODEX_HOME=/principal"}
	if !slices.Equal(runner.process.Env, want) || !slices.Equal(turnEnv, before) {
		t.Fatalf("turn environment %q; want unique last-wins %q", runner.process.Env, want)
	}
}

func TestSelectedCredentialLeaseOverridesPersistentAndWorkspaceHomes(t *testing.T) {
	runner := &environmentRunner{}
	executor := codexcli.New(codexcli.Config{Bin: "codex", Runner: runner, CodexHome: "/old-persistent", Env: []string{"PATH=/usr/bin", "HOME=/old", "CODEX_HOME=/other"}})
	_, err := executor.Run(t.Context(), ports.Turn{Home: "/workspace-home", CredentialHome: "/private-selected-lease", UserPrompt: "hi"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range runner.process.Env {
		if entry == "HOME=/old" || entry == "CODEX_HOME=/other" || entry == "CODEX_HOME=/old-persistent" {
			t.Fatalf("foreign auth home inherited: %s", entry)
		}
	}
	if !slices.Contains(runner.process.Env, "HOME=/private-selected-lease") || !slices.Contains(runner.process.Env, "CODEX_HOME=/private-selected-lease") {
		t.Fatal("exact lease not selected")
	}
}

func TestOwnKeyReachesOnlyItsTurnProcess(t *testing.T) {
	t.Parallel()
	const key = "sk-synthetic-own-key-0001"
	runner := &environmentRunner{}
	executor := codexcli.New(codexcli.Config{Bin: "codex", Runner: runner, CodexHome: "/principal-login", Env: []string{"PATH=/usr/bin", "OPENAI_API_KEY=sk-deployment"}})
	if _, err := executor.Run(t.Context(), ports.Turn{Home: "/turn-home", ProviderAPIKey: key, UserPrompt: "hi"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"CODEX_API_KEY=" + key, "OPENAI_API_KEY=" + key, "CODEX_HOME=/turn-home/.codex"} {
		if !slices.Contains(runner.process.Env, want) {
			t.Fatalf("own-key turn environment lacks %q", want)
		}
	}
	if slices.Contains(runner.process.Env, "CODEX_HOME=/principal-login") || slices.Contains(runner.process.Argv, key) || strings.Contains(string(runner.process.Stdin), key) {
		t.Fatal("own key must not meet the principal login, argv or prompt")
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

func TestOwnLoginKeepsTheOwnersHomeAndIsNotBlockedWithoutIsolation(t *testing.T) {
	t.Parallel()
	runner := &environmentRunner{}
	executor := codexcli.New(codexcli.Config{Bin: "codex", Runner: runner, OwnLogin: true, AllowVersion: true, Env: []string{"PATH=/usr/bin", "HOME=/Users/owner"}})
	if _, err := executor.Run(t.Context(), ports.Turn{Env: []string{"HOME=/state/sessions/k/home"}, Home: "/state/sessions/k/home", Workdir: "/state/sessions/k/work", UserPrompt: "hi"}, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(runner.process.Env, "HOME=/Users/owner") || slices.ContainsFunc(runner.process.Env, func(kv string) bool { return strings.HasPrefix(kv, "CODEX_HOME=") }) {
		t.Fatalf("own login environment %q", runner.process.Env)
	}
	if !slices.Contains(runner.process.Argv, "read-only") || !slices.Contains(runner.process.Argv, "/state/sessions/k/work") {
		t.Fatalf("own computer must keep the read-only sandbox in the worker folder: %q", runner.process.Argv)
	}
}
