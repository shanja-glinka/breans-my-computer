package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// ownLoginEnv is the CLI environment of a personal worker on its owner's
// computer (IMPL-050 owner model 4): the base environment plus the owner's
// HOME and provider config directories when exported, so the CLI finds the
// owner's existing login. No other variable of the owner's shell is copied.
func ownLoginEnv(base []string) []string {
	env := slices.Clone(base)
	for _, name := range []string{"HOME", "USER", "XDG_CONFIG_HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR"} {
		if value := os.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func ownProviderEnv(base []string, claudeBin string) []string {
	env := ownLoginEnv(base)
	if clisupport.IsClaudeWorkExecutable(claudeBin) {
		env = slices.DeleteFunc(env, func(value string) bool { return strings.HasPrefix(value, "CLAUDE_CONFIG_DIR=") })
		if home := os.Getenv("HOME"); filepath.IsAbs(home) {
			env = append(env, "CLAUDE_CONFIG_DIR="+filepath.Join(home, ".claude-work"))
		}
	}
	return env
}

// requireOwnCLI explains a missing CLI before the worker announces itself. A computer of an executor set (IMPL-067 B7b)
// needs the CLI of each executor it selects.
func requireOwnCLI(cfg config.HostWorkerConfig, runner ports.ProcessRunner) error {
	for _, executor := range cfg.PersonalExecutors() {
		if wire.APIExecutor(executor) {
			continue
		}
		bin, login := cfg.CodexBin, "codex login"
		if executor == "claude" {
			bin, login = cfg.ClaudeBin, "claude, затем /login"
		}
		if _, err := runner.Resolve(bin); err != nil {
			return fmt.Errorf("персональный воркер: CLI %s (%q) не найден — установите %s и выполните вход на этом компьютере (%s)", executor, bin, executor, login)
		}
	}
	return nil
}
