package worksession

import (
	"errors"
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

func TestComputerEnvironmentKeepsOnlyAccountAndProviderSettings(t *testing.T) {
	account := Account{Name: "owner", Home: t.TempDir(), Shell: "/bin/sh"}
	launcher := NewShellLauncher(ShellLauncherConfig{
		Account: func() (Account, error) { return account, nil },
		Usable:  func(string) bool { return true },
	})
	env, err := computerEnv(launcher, account.Home, "/opt/breans/desktop", []string{
		"PATH=/bin:/usr/bin", "CLAUDE_CONFIG_DIR=/private/claude", "CODEX_HOME=/private/codex",
		"CODEX_API_KEY=service-key", "OPENAI_BASE_URL=https://service.invalid", "BREANS_WORK_SHELL=foreign", "BREANS_DESKTOP_ROLE=foreign",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"HOME=" + account.Home, "PATH=/bin:/usr/bin", "CLAUDE_CONFIG_DIR=/private/claude", "CODEX_HOME=/private/codex",
		"BREANS_DESKTOP=/opt/breans/desktop", "BREANS_DESKTOP_ROLE=cooperator",
	} {
		if !slices.Contains(env, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, denied := range []string{"CODEX_API_KEY=service-key", "OPENAI_BASE_URL=https://service.invalid", "BREANS_WORK_SHELL=foreign", "BREANS_DESKTOP_ROLE=foreign"} {
		if slices.Contains(env, denied) {
			t.Errorf("unexpected %s", denied)
		}
	}
}

func TestComputerAgentPaneIsRetiredOnEveryLauncher(t *testing.T) {
	for _, launcher := range []Launcher{{Personal: true}, {Personal: true, Fake: true}, {Isolated: true}} {
		for _, executor := range []string{"claude", "codex"} {
			args := ws1.StartArgs{Computer: true, Executor: executor, Key: "a1b2c3d4e5f6a7b8", Profile: "write"}
			launch, err := launcher.Launch(args, t.TempDir(), t.TempDir(), "")
			if !errors.Is(err, ports.ErrIsolationRequired) || len(launch.Argv) > 0 {
				t.Fatalf("%s created a computer pane: argv %v, error %v", executor, launch.Argv, err)
			}
		}
	}
}
