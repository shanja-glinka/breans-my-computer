package worksession

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// Owner decision of 5 October 2026: after the agent CLI of a session exits,
// the same pane continues as an interactive shell in the same folder and
// sandbox, with a short hint; `agent` runs the same CLI again with the same
// arguments; leaving the shell ends the session. On a shared host the root
// launcher of projects/ops/viena does this inside the agent's unit (its
// fixed session mode); on the owner's own machine and on a fake host the
// host binary does it with the subcommands below. Neither takes a command
// from a request: the CLI argv is the one the launcher built.
const (
	// AgentShellCommand is the subcommand of the host binary that runs the
	// agent CLI given after "--", then the shell.
	AgentShellCommand = "agent-shell"
	// AgentAgainCommand is the subcommand behind the shell's `agent`: it runs
	// the CLI of [AgentArgvEnv] once more and returns its exit code.
	AgentAgainCommand = "agent-again"
	// AgentArgvEnv carries the CLI argv (JSON) from the wrapper to `agent`.
	AgentArgvEnv = "BREANS_AGENT_ARGV"
	// AgentExitEnv is the last exit code of the CLI inside the shell.
	AgentExitEnv = "BREANS_AGENT_EXIT"
	// AgentTitle is the pane title while the agent CLI runs (until the CLI
	// sets its own).
	AgentTitle = "breans:agent"
	// ShellTitlePrefix starts the pane title of the shell phase; the CLI's
	// exit code follows it. The host reports the phase from this title.
	ShellTitlePrefix = "breans:shell:"
	// Shell is the interactive shell of the shell phase.
	Shell = "/bin/bash"
)

// terminalReset leaves an alternate screen and shows the cursor a crashed
// TUI may have left behind; both are no-ops otherwise.
const terminalReset = "\x1b[?1049l\x1b[?25h\x1b[0m"

// shellHint is the short note shown when the CLI exited (ru and en).
const shellHint = "\r\n── Агент завершился (код %d). Это оболочка в той же папке: `agent` — запустить агента снова, `exit` — завершить сессию.\r\n" +
	"── The agent exited (code %d). This is a shell in the same folder: `agent` starts it again, `exit` ends the session.\r\n"

// ShellTitle is the pane title of the shell phase after exit code code.
func ShellTitle(code int) string { return ShellTitlePrefix + strconv.Itoa(code) }

// ParseShellTitle reads a pane title: the shell phase and the CLI's exit
// code, or false for any other title (the agent phase).
func ParseShellTitle(title string) (code int, shell bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(title), ShellTitlePrefix)
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 0 || n > 255 {
		return 0, true
	}
	return n, true
}

// AgentShellArgv wraps the CLI argv into the agent-then-shell subcommand of
// the host binary self.
func AgentShellArgv(self string, argv []string) []string {
	return append([]string{self, AgentShellCommand, "--"}, argv...)
}

var errAgentArgv = errors.New("agent argv: an absolute program is required")

// runAgentOnce sets the agent title, runs argv on the inherited terminal
// and returns its exit code. While it runs, an interrupt or quit from the
// terminal is the CLI's alone: this process only waits (the CLI gets the
// default dispositions back on exec).
func runAgentOnce(argv []string, out io.Writer) int {
	title(out, AgentTitle)
	if len(argv) == 0 || !filepath.IsAbs(argv[0]) {
		_, _ = fmt.Fprintln(os.Stderr, errAgentArgv)
		return 127
	}
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGQUIT)
	defer signal.Stop(signals)
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec,noctx // the launcher-built CLI argv, never a request's command
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	code := cmd.ProcessState.ExitCode()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			code = 128 + int(ws.Signal())
		}
	case err != nil:
		_, _ = fmt.Fprintln(os.Stderr, "agent:", err)
		code = 127
	}
	if code < 0 || code > 255 {
		code = 255
	}
	// Whatever reached the terminal for the CLI but was not read by it — a
	// start task pasted just before it exited, keys typed ahead — would be
	// read by the shell as a command: it is discarded before the shell (or
	// the shell's prompt after `agent`) can read it.
	_ = discardInput(int(os.Stdin.Fd()))
	_, _ = fmt.Fprint(out, terminalReset)
	_, _ = fmt.Fprintf(out, shellHint, code, code)
	title(out, ShellTitle(code))
	return code
}

// AgainArgv is the argv `agent` runs after the CLI exited: the same one,
// except that a Claude session started with --session-id continues with
// --resume (Claude refuses an id that is already in use). The root
// launcher's session-again does the same.
func AgainArgv(argv []string) []string {
	out := slices.Clone(argv)
	for i := 0; i+1 < len(out); i++ {
		if out[i] == "--session-id" {
			out[i] = "--resume"
		}
	}
	return out
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// ShellEnv is the environment of the shell phase: base without earlier
// wrapper entries, plus the CLI argv for `agent`, the last exit code, a
// prompt that keeps the shell title (so the host sees the phase even after
// another program renamed the pane) and the exported `agent` function that
// runs again (argv of the fixed program that re-runs the CLI).
func ShellEnv(base, cliArgv []string, code int, again []string) ([]string, error) {
	raw, err := json.Marshal(cliArgv)
	if err != nil {
		return nil, err
	}
	quoted := make([]string, len(again))
	for i, a := range again {
		quoted[i] = shellQuote(a)
	}
	env := make([]string, 0, len(base)+5)
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case AgentArgvEnv, AgentExitEnv, "PROMPT_COMMAND", "PS1", "BASH_FUNC_agent%%", "BASH_ENV", "ENV":
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		AgentArgvEnv+"="+string(raw),
		AgentExitEnv+"="+strconv.Itoa(code),
		`PROMPT_COMMAND=printf '\033]2;`+ShellTitlePrefix+`%s\007' "${`+AgentExitEnv+`:-0}"`,
		`PS1=\w \$ `,
		"BASH_FUNC_agent%%=() {  "+strings.Join(quoted, " ")+"; "+AgentExitEnv+"=$?; return $"+AgentExitEnv+"; }",
	), nil
}

// ShellArgv is the interactive shell of the shell phase: no profile or rc
// file, so nothing replaces the `agent` function or the title.
func ShellArgv() []string { return []string{Shell, "--noprofile", "--norc", "-i"} }

// RunAgentShell is [AgentShellCommand]: the CLI after "--" runs once, then
// this process becomes the shell (exec), so leaving the shell ends the
// pane and with it the session. self is this binary (for `agent`).
func RunAgentShell(args []string, self string, out io.Writer) int {
	if len(args) >= 4 && args[0] == "--tool-token-file" && args[2] == "--" {
		if token, err := consumeToolToken(args[1]); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "agent-shell: private tool launch unavailable")
			return 126
		} else if err := os.Setenv("BREANS_TOOL_TOKEN", token); err != nil {
			return 126
		}
		args = args[2:]
	}
	if len(args) < 2 || args[0] != "--" {
		_, _ = fmt.Fprintln(os.Stderr, "usage: agent-shell -- <cli> [args]")
		return 2
	}
	cli := args[1:]
	code := runAgentOnce(cli, out)
	env, err := ShellEnv(os.Environ(), AgainArgv(cli), code, []string{self, AgentAgainCommand})
	if err != nil {
		return 1
	}
	shell := ShellArgv()
	err = syscall.Exec(shell[0], shell, env) //nolint:gosec // the fixed shell of the session, no request input
	_, _ = fmt.Fprintln(os.Stderr, "agent-shell:", err)
	return 127
}

// RunAgentAgain is [AgentAgainCommand]: the CLI of [AgentArgvEnv] runs once
// more on the shell's terminal; its exit code is returned.
func RunAgentAgain(out io.Writer) int {
	var argv []string
	if err := json.Unmarshal([]byte(os.Getenv(AgentArgvEnv)), &argv); err != nil || len(argv) == 0 {
		_, _ = fmt.Fprintln(os.Stderr, "agent: this shell has no agent to start")
		return 127
	}
	return runAgentOnce(argv, out)
}

// Subcommand runs a session subcommand of the host binary (or of a test
// binary standing in for it) named by args[1] — the fake agent, the
// agent-then-shell wrapper or the shell's `agent` — and returns its exit
// code; ok is false when args name none of them.
func Subcommand(args []string) (code int, ok bool) {
	if len(args) < 2 {
		return 0, false
	}
	switch args[1] {
	case FakeSessionCommand:
		return RunFake(args[2:], os.Stdin, os.Stdout), true
	case AgentShellCommand:
		self, err := os.Executable()
		if err != nil {
			return 127, true
		}
		return RunAgentShell(args[2:], self, os.Stdout), true
	case AgentAgainCommand:
		return RunAgentAgain(os.Stdout), true
	}
	return 0, false
}
