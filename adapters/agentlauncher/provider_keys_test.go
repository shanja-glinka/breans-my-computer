package agentlauncher

import (
	"slices"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestIsolatedOwnKeyTravelsOnlyAsFirstStdinLine(t *testing.T) {
	t.Parallel()
	const key = "sk-synthetic-own-key-000001"
	iso := New(Config{Sudo: "/usr/bin/sudo", Launcher: "/usr/local/lib/threads-agent/launch", SecretEnv: []string{"ANTHROPIC_API_KEY", "CODEX_API_KEY", "OPENAI_API_KEY"}})
	p := ports.Process{Argv: []string{"/cli/codex", "exec", "-"}, Stdin: []byte("prompt"), Env: []string{"PATH=/usr/bin", "HOME=/s/k/home", "CODEX_HOME=/s/k/home/.codex", "CODEX_API_KEY=" + key, "OPENAI_API_KEY=" + key}}
	argv, env, stdin, err := iso.TurnCommand(p, "abc", 1024)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/usr/bin/sudo", "-n", "/usr/local/lib/threads-agent/launch", "run", "--turn", "abc", "--dir", "/", "--rss-kb", "1024", "--secret-stdin", "CODEX_API_KEY,OPENAI_API_KEY",
		"--env", "HOME=/s/k/home", "--env", "CODEX_HOME=/s/k/home/.codex", "--", "/cli/codex", "exec", "-",
	}
	if !slices.Equal(argv, want) || string(stdin) != key+"\nprompt" || strings.Contains(strings.Join(append(argv, env...), " "), key) {
		t.Fatalf("argv %q env %q", argv, env)
	}
	if _, _, stdin, err := iso.TurnCommand(ports.Process{Argv: []string{"/cli/codex"}, Stdin: []byte("p"), Env: []string{"HOME=/s/k/home"}}, "abc", 1); err != nil || string(stdin) != "p" {
		t.Fatalf("a turn without a key keeps its stdin: %v", err)
	}
	for _, bad := range [][]string{{"CODEX_API_KEY=" + key, "OPENAI_API_KEY=sk-another-own-key-0002"}, {"ANTHROPIC_API_KEY=short"}, {"OPENAI_API_KEY=sk-with space-in-the-key-01"}} {
		if _, _, _, err := iso.TurnCommand(ports.Process{Argv: []string{"/cli/codex"}, Env: bad}, "abc", 1); err == nil || strings.Contains(err.Error(), "sk-") {
			t.Fatalf("%q must be refused without echo: %v", bad, err)
		}
	}
	if _, _, err := iso.Command(ports.Process{Argv: []string{"/cli/codex"}, Env: []string{"CODEX_API_KEY=" + key}}, "abc", 1); err == nil || strings.Contains(err.Error(), key) {
		t.Fatal("logins and probes never pass a key through --env")
	}
}
