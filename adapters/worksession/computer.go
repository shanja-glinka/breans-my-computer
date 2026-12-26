package worksession

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

// computerArgv starts the CLI through the account's login shell with the same
// clean environment as the owner's terminal. No service environment survives env -i
// except the provider sign-in folders the program runs with (providerHomeEnv) and its PATH (programPath).
func computerArgv(key, dir string, argv, env []string) ([]string, error) {
	base, shell, err := computerEnvironment(NewShellLauncher(ShellLauncherConfig{}), key, dir, env)
	if err != nil {
		return nil, err
	}
	base = append([]string{"/usr/bin/env", "-i"}, base...)
	var command strings.Builder
	command.WriteString("exec")
	for _, arg := range argv {
		command.WriteByte(' ')
		command.WriteString(shellQuote(arg))
	}
	// csh and tcsh take -l only alone (as ShellArgv knows): they run the command without -l and read their rc file, the
	// other shells start as a login shell so the account's profile sets PATH.
	if b := filepath.Base(shell); b == "csh" || b == "tcsh" {
		return append(base, shell, "-c", command.String()), nil
	}
	return append(base, shell, "-l", "-c", command.String()), nil
}

// ComputerEnv builds a clean environment for an assistant in the account home without running shell startup files.
func ComputerEnv(dir, desktop string, env []string) ([]string, error) {
	return computerEnv(NewShellLauncher(ShellLauncherConfig{}), dir, desktop, env)
}

// computerEnv adds the assistant's desktop environment to the shared account settings.
func computerEnv(launcher *ShellLauncher, dir, desktop string, env []string) ([]string, error) {
	out, _, err := computerEnvironment(launcher, "assistant", dir, env)
	if err != nil {
		return nil, err
	}
	out = slices.DeleteFunc(out, func(kv string) bool { return strings.HasPrefix(kv, "BREANS_WORK_SHELL=") })
	if filepath.IsAbs(desktop) {
		out = append(out, "BREANS_DESKTOP="+desktop, clisupport.ManagedDesktopRoleEnv+"="+clisupport.ManagedDesktopCooperator)
	}
	return out, nil
}

// computerEnvironment selects the account's own environment for both command entry points.
func computerEnvironment(l *ShellLauncher, key, dir string, env []string) (base []string, shell string, err error) {
	base, err = l.ShellArgv(key)
	if err != nil {
		return nil, "", err
	}
	a, err := l.Account()
	if err != nil {
		return nil, "", err
	}
	if dir != a.Home {
		return nil, "", ErrInvalid
	}
	shell, err = l.Shell(a)
	if err != nil {
		return nil, "", err
	}
	i := slices.Index(base, shell)
	if i < 0 {
		return nil, "", ErrInvalid
	}
	// The folders of the owner's sign-in the program itself runs with (CLAUDE_CONFIG_DIR, CODEX_HOME) pass into the clean environment:
	// without them the CLI reads its default folder, where the chosen sign-in is not, and stops at its login screen (9.12, live check).
	base = append(slices.Clip(base[2:i]), providerHomeEnv(env)...)
	// The program's PATH replaces the system default: it is the owner's PATH the program was installed with, where its CLI and a
	// profile launcher's own CLI are found. A login shell that sets PATH only in its interactive rc file (zsh: ~/.zshrc) leaves the
	// default otherwise, and a launcher such as claude-work, which runs "claude" by name, stops with 127 (9.12, live check).
	if path, ok := programPath(env); ok {
		for n, kv := range base {
			if strings.HasPrefix(kv, "PATH=") {
				base[n] = path
			}
		}
	}
	return base, shell, nil
}

// programPath returns PATH=<the program's PATH>: the last value in env, when it is set and carries no control character.
func programPath(env []string) (string, bool) {
	value := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			value = v
		}
	}
	if value == "" || strings.ContainsAny(value, "\x00\n\r\t") {
		return "", false
	}
	return "PATH=" + value, true
}

// providerHomeNames are the variables that name the folder of a provider's sign-in; only they cross into the clean environment of a
// session on the owner's computer.
var providerHomeNames = []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME"} //nolint:gochecknoglobals // a constant set, never written

// providerHomeEnv returns the provider sign-in folders set in env, each once (the last value wins, as for a process): an absolute,
// clean path only, so nothing else of the program's environment reaches the shell.
func providerHomeEnv(env []string) []string {
	var out []string
	for _, name := range providerHomeNames {
		value := ""
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, name+"="); ok {
				value = v
			}
		}
		if value == "" || !filepath.IsAbs(value) || filepath.Clean(value) != value || strings.ContainsAny(value, "\x00\n\r\t") {
			continue
		}
		out = append(out, name+"="+value)
	}
	return out
}
