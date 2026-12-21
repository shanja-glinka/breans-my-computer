package orchestration

import "context"

// WorkShellLauncher builds the pane command of the terminal of a work: the interactive login shell of the owner of the computer, started
// as the owner, with a clean environment (IMPL-071 З5, owner decision of 15 November 2026). The terminal is a real one: no sandbox, no
// read-only profile; it is the owner's own shell on the owner's computer in the folder of the work.
type WorkShellLauncher interface {
	// ShellArgv returns the argv of the pane: `env -i` with an explicit list (HOME, USER, LOGNAME, SHELL, TERM, the locale, the
	// system's default PATH and BREANS_WORK_SHELL=id), then the user's login shell as a login, interactive shell. Nothing of the
	// program's own environment reaches the shell: the shell loads the user's profile itself. id is the session id the shell carries
	// in BREANS_WORK_SHELL, the mark by which the stop finds the processes of the shell.
	ShellArgv(id string) ([]string, error)
}

// ShellProbeSpec is one probe of the terminal of a work: the pane is started by the real path (tmux, the owner's login shell on a
// PTY) with Argv, in Dir, and a script and keystrokes check what a real terminal must do.
type ShellProbeSpec struct {
	// Key is the opaque tmux key of the probe session and Marker the nonce of its result lines.
	Key, Marker string
	Argv        []string
	// Dir is the working directory of the pane: the folder of the probe's fixture, which the shell must be in and may write.
	Dir string
	// ID is the value of BREANS_WORK_SHELL the shell must show.
	ID string
	// Home is the home directory the shell must show.
	Home string
}

// ShellProbeResult is what the pane printed: one verdict per check. A check that printed nothing is missing and fails.
type ShellProbeResult struct {
	Verdicts map[string]string
}

// ShellProber runs [ShellProbeSpec] through tmux with the secrets of the program planted in the tmux server's environment (a token,
// SSH_AUTH_SOCK, an exported function): a shell that shows any of them leaks the environment of the program.
type ShellProber interface {
	ProbeShell(ctx context.Context, spec ShellProbeSpec) (ShellProbeResult, error)
}
