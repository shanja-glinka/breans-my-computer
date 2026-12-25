package agentlauncher

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestAgentIsolationCommandPassesOnlyAllowListedEnvironment(t *testing.T) {
	iso := &Launcher{sudo: "/usr/bin/sudo", launcher: "/usr/local/lib/threads-agent/launch"}
	argv, env, err := iso.Command(ports.Process{Argv: []string{"/cli/codex", "exec", "-"}, Env: []string{"PATH=/usr/bin", "HOME=/s/k/home", "CODEX_HOME=/p/codex"}}, "abc", 1024)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/usr/bin/sudo", "-n", "/usr/local/lib/threads-agent/launch", "run", "--turn", "abc", "--dir", "/", "--rss-kb", "1024",
		"--env", "HOME=/s/k/home", "--env", "CODEX_HOME=/p/codex", "--", "/cli/codex", "exec", "-",
	}
	if !slices.Equal(argv, want) || !slices.Equal(env, []string{"PATH=/usr/bin:/bin"}) {
		t.Fatalf("argv %q env %q", argv, env)
	}
	if _, _, err := iso.Command(ports.Process{Argv: []string{"/cli/codex"}, Env: []string{"OPENAI_API_KEY=x"}}, "abc", 1); err == nil {
		t.Fatal("an environment entry outside the allow-list must be refused")
	}
}

func TestAgentIsolationShareOpensOnlyTheSessionTree(t *testing.T) {
	state := t.TempDir()
	work := filepath.Join(state, "sessions", "binding", "work")
	if err := os.MkdirAll(filepath.Join(work, ".attachments"), 0o700); err != nil {
		t.Fatal(err)
	}
	schema := filepath.Join(work, ".output-schema.json")
	if err := os.WriteFile(schema, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	iso := &Launcher{sessions: filepath.Join(state, "sessions")}
	if err := iso.Share(work); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(filepath.Dir(work), "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := iso.Share(work); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{filepath.Dir(work): 0o750, work: 0o750, schema: 0o640, home: 0o770} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s: mode %v, want %v (%v)", path, info.Mode().Perm(), want, err)
		}
	}
	if err := iso.Share(filepath.Join(state, "elsewhere", "work")); err == nil {
		t.Fatal("a workdir outside the session tree must be refused")
	}
}

func TestAgentIsolationEnvironmentIsUniqueAndLastWins(t *testing.T) {
	iso := &Launcher{sudo: "/usr/bin/sudo", launcher: "/launcher"}
	for _, providerHome := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Run(providerHome, func(t *testing.T) {
			argv, _, err := iso.Command(ports.Process{Argv: []string{"/cli"}, Env: []string{"LANG=C", "HOME=/old", providerHome + "=/old", "LANG=C.UTF-8", "HOME=/turn", providerHome + "=/principal", "PATH=/ignored", "LANG=C.UTF-8"}}, "turn", 1024)
			if err != nil {
				t.Fatal(err)
			}
			var entries []string
			for index, arg := range argv {
				if arg == "--env" {
					entries = append(entries, argv[index+1])
				}
			}
			want := []string{"LANG=C.UTF-8", "HOME=/turn", providerHome + "=/principal"}
			if !slices.Equal(entries, want) {
				t.Fatalf("systemd environment %q; want %q", entries, want)
			}
		})
	}
	for _, entries := range [][]string{{"LANG=C", "OPENAI_API_KEY=old", "OPENAI_API_KEY=new"}, {"LANG=C", "LANG"}} {
		if _, _, err := iso.Command(ports.Process{Argv: []string{"/cli"}, Env: entries}, "turn", 1024); err == nil {
			t.Fatal("normalization must not bypass allow-list validation")
		}
	}
}

// The quota probe is one run turn on its login folder: the argv a provider turn
// gets, with the probe as the executable and no caller-chosen environment.
func TestUsageProbeIsOneRunTurnOnItsLease(t *testing.T) {
	iso := &Launcher{sudo: "/usr/bin/sudo", launcher: "/launch"}
	home := "/run/threads-provider-credentials/lease-" + strings.Repeat("a", 24)
	argv, env, err := iso.Command(ports.Process{Argv: []string{UsageProbe, "--codex-home", home}, Env: []string{"HOME=" + home, "LANG=C.UTF-8", "CODEX_HOME=" + home}}, "turn", 524288)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/usr/bin/sudo", "-n", "/launch", "run", "--turn", "turn", "--dir", "/", "--rss-kb", "524288",
		"--env", "HOME=" + home, "--env", "LANG=C.UTF-8", "--env", "CODEX_HOME=" + home, "--", UsageProbe, "--codex-home", home,
	}
	if !slices.Equal(argv, want) || !slices.Equal(env, []string{"PATH=/usr/bin:/bin"}) {
		t.Fatalf("argv %q env %q", argv, env)
	}
}

// N5: a run names the principal whose login folder it takes; the launcher refuses any
// other folder, so the argument goes out with the run and never after it.
func TestCommandNamesThePrincipalOfItsLoginFolder(t *testing.T) {
	iso := &Launcher{sudo: "/usr/bin/sudo", launcher: "/launch"}
	home := "/var/lib/threads-agent/principals/viena-codex/candidates/login-" + strings.Repeat("a", 32)
	argv, _, err := iso.Command(ports.Process{Principal: "viena-codex", Argv: []string{"/cli/codex", "exec", "-"}, Env: []string{"HOME=" + home, "CODEX_HOME=" + home}}, "abc", 1024)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/usr/bin/sudo", "-n", "/launch", "run", "--turn", "abc", "--dir", "/", "--rss-kb", "1024", "--principal", "viena-codex",
		"--env", "HOME=" + home, "--env", "CODEX_HOME=" + home, "--", "/cli/codex", "exec", "-",
	}
	if !slices.Equal(argv, want) {
		t.Fatalf("argv %q", argv)
	}
}
