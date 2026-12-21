package worksession

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// ParseShellProbe reads the verdict lines "@@<marker>.<name>=<value>" of a pane's screen. Only output lines count: the lines of the
// script typed into the shell never begin with the marker, because the script prints it through printf.
func ParseShellProbe(screen, marker string) map[string]string {
	out := map[string]string{}
	prefix := "@@" + marker + "."
	for line := range strings.SplitSeq(strings.ReplaceAll(screen, "\r", ""), "\n") {
		line = strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		name, value, ok := strings.Cut(rest, "=")
		if !ok || name == "" {
			continue
		}
		out[name] = value
	}
	return out
}

// shellScript is run by sh from the interactive shell of the pane (`sh <file>`, so the syntax is the same whatever the owner's shell is):
// the checks of a real terminal. It prints one verdict per check through printf, so the echo of the typed command never counts as a
// result. @MARK@ is the nonce, the other @…@ are quoted values of the probe. grep -c prints 0 and exits 1 when nothing matches, which
// is the answer wanted.
const shellScript = `N=@MARK@
r() { printf '@@%s.%s=%s\n' "$N" "$1" "$2"; }
if [ -t 0 ] && [ -t 1 ]; then r tty yes; else r tty no; fi
r cwd "$(pwd -P)"
r home "$HOME"
r mark "$BREANS_WORK_SHELL"
r secret_env "$(env | grep -c -F -e probe-secret-token-value -e @SOCK@ -e probe_leak_fn)"
if echo x > @FOLDER@/probe-new 2>/dev/null; then r write_folder allowed; else r write_folder denied; fi
r script done`

const (
	shellProbeStep    = 200 * time.Millisecond
	shellProbeTimeout = 60 * time.Second
	// probeSleep is the sleep the job-control steps start: its seconds are unusual, so pgrep finds that job and no other.
	probeSleep = "31337"
)

// shellProbeSecrets are what the program plants in the environment of the tmux server of the probe. None of them may be in the shell.
func shellProbeSecrets(socket string) []string {
	return []string{"BREANS_PROBE_TOKEN=probe-secret-token-value", "SSH_AUTH_SOCK=" + socket, "BASH_FUNC_probe_leak_fn%%=() { echo leaked; }", "PATH=/usr/bin:/bin"}
}

// ShellProber drives the probe of the terminal through a private tmux of its own, whose environment carries the secrets.
type ShellProber struct {
	bin, stateDir string
}

var _ ports.ShellProber = (*ShellProber)(nil)

// NewShellProber returns a prober that runs tmux bin with its servers in stateDir.
func NewShellProber(bin, stateDir string) *ShellProber {
	return &ShellProber{bin: bin, stateDir: stateDir}
}

// ProbeShell implements [ports.ShellProber]: the real path, tmux then the owner's login shell on a PTY. The script checks the PTY, the
// folder, the home, the mark, that no planted secret is in the shell and that the folder is written; the keystrokes check the job control
// (Ctrl+C returns the prompt, Ctrl+Z stops a job, fg resumes it, Ctrl+C ends it).
func (p *ShellProber) ProbeShell(ctx context.Context, spec ports.ShellProbeSpec) (res ports.ShellProbeResult, err error) {
	dir := filepath.Join(p.stateDir, "probe-"+spec.Key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return res, err
	}
	planted := filepath.Join(dir, "planted-agent.sock")
	t, err := New(Config{Bin: p.bin, StateDir: dir, Env: shellProbeSecrets(planted)})
	if err != nil {
		return res, err
	}
	if err := t.Start(ctx, ports.WorkSessionSpec{Key: spec.Key, Dir: spec.Dir, Argv: spec.Argv, Cols: 200, Rows: 50}); err != nil {
		return res, fmt.Errorf("start the probe shell: %w", err)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		err = errors.Join(err, t.Stop(stopCtx, spec.Key))
	}()
	script := strings.NewReplacer("@MARK@", spec.Marker, "@FOLDER@", shq(spec.Dir), "@SOCK@", shq(planted)).Replace(shellScript)
	// A login shell loads the profile of the owner before its prompt; what is typed meanwhile waits in the PTY.
	if err := sleep(ctx, time.Second); err != nil {
		return res, err
	}
	scriptPath := filepath.Join(spec.Dir, "probe.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		return res, err
	}
	if err := t.Type(ctx, spec.Key, []byte("sh "+shq(scriptPath))); err != nil {
		return res, err
	}
	seen := func(name string) (string, bool) {
		screen, err := t.Capture(ctx, spec.Key)
		if err != nil {
			return "", false
		}
		v, ok := ParseShellProbe(string(screen), spec.Marker)[name]
		return v, ok
	}
	if err := waitFor(ctx, func() bool { _, ok := seen("script"); return ok }); err != nil {
		screen, _ := t.Capture(ctx, spec.Key)
		return res, fmt.Errorf("the checks did not finish: %w; screen: %q", err, tail(string(screen), 1500))
	}
	// The verdict lines the owner's shell prints are portable (printf, command substitution, ps, pgrep), so the same keystrokes work in
	// bash, zsh and fish.
	say := func(name, value string) string {
		return fmt.Sprintf("printf '@@%%s.%s=%%s\\n' %s %s", name, spec.Marker, value)
	}
	job := "sleep " + probeSleep
	steps := func(commands ...string) error {
		for _, c := range commands {
			if err := t.Type(ctx, spec.Key, []byte(c)); err != nil {
				return err
			}
		}
		return nil
	}
	pause := func() error { return sleep(ctx, 500*time.Millisecond) }
	// Ctrl+C interrupts the foreground job and the prompt returns.
	if err := steps(job); err != nil {
		return res, err
	}
	if err := pause(); err != nil {
		return res, err
	}
	if err := t.Keys(ctx, spec.Key, "C-c"); err != nil {
		return res, err
	}
	if err := steps(say("ctrlc", "returned")); err != nil {
		return res, err
	}
	if err := waitFor(ctx, func() bool { _, ok := seen("ctrlc"); return ok }); err != nil {
		return res, fmt.Errorf("Ctrl+C did not return the prompt: %w", err)
	}
	// Ctrl+Z stops the job (its state is T), fg resumes it, Ctrl+C ends it: no job is left.
	if err := steps(job); err != nil {
		return res, err
	}
	if err := pause(); err != nil {
		return res, err
	}
	if err := t.Keys(ctx, spec.Key, "C-z"); err != nil {
		return res, err
	}
	if err := steps(say("ctrlz_stopped", `"$(ps -o stat= -p $(pgrep -f '`+job+`') | tr -d ' ' | cut -c1)"`)); err != nil {
		return res, err
	}
	if err := waitFor(ctx, func() bool { _, ok := seen("ctrlz_stopped"); return ok }); err != nil {
		return res, fmt.Errorf("Ctrl+Z did not stop the job: %w", err)
	}
	if err := steps("fg"); err != nil {
		return res, err
	}
	if err := pause(); err != nil {
		return res, err
	}
	if err := t.Keys(ctx, spec.Key, "C-c"); err != nil {
		return res, err
	}
	if err := steps(say("fg_finished", `"$(pgrep -f '`+job+`' | wc -l | tr -d ' ')"`)); err != nil {
		return res, err
	}
	_ = waitFor(ctx, func() bool { _, ok := seen("fg_finished"); return ok })
	screen, err := t.Capture(ctx, spec.Key)
	if err != nil {
		return res, err
	}
	return ports.ShellProbeResult{Verdicts: ParseShellProbe(string(screen), spec.Marker)}, nil
}

// tail returns the last n bytes of s: what the probe shows of a screen that never printed its verdicts.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// shq quotes a path for bash.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// waitFor polls cond until it holds or the probe's deadline passes.
func waitFor(ctx context.Context, cond func() bool) error {
	deadline := time.Now().Add(shellProbeTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			return errors.New("timeout")
		}
		if err := sleep(ctx, shellProbeStep); err != nil {
			return err
		}
	}
	return nil
}
