package hostworker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// ShellProbeBackend is what the probe of the terminal needs from the host: the prober that drives tmux with the secrets planted, and
// the launcher that builds the pane command. A WorkHost without it earns no work_shell_v1.
type ShellProbeBackend struct {
	Prober   ports.ShellProber
	Launcher ports.WorkShellLauncher
	// Home is the home directory the launcher's account has; the probe requires the shell to show it.
	Home func() (string, error)
}

// probeShell runs the probe of the terminal and keeps its result for the registrations: the capability is announced while the last
// probe passed. The probe is never skipped: no prober, no launcher, a failed fixture or a check that printed nothing leave the
// capability out (IMPL-071 Z5). It does not depend on any CLI: a computer with tmux and a login shell earns it.
func (w *Worker) probeShell(ctx context.Context) {
	host := w.cfg.Work
	ok := false
	switch {
	case host == nil || host.Shell == nil || host.Shell.Prober == nil || host.Shell.Launcher == nil || host.Shell.Home == nil:
	default:
		failures, err := RunShellProbe(ctx, host)
		switch {
		case err != nil:
			w.log.WarnContext(ctx, "work shell probe failed", slog.Any("error", err))
		case len(failures) > 0:
			w.log.WarnContext(ctx, "work shell probe refused the terminal", slog.Any("failures", failures))
		default:
			ok = true
		}
	}
	w.shellOK.Store(ok)
}

// shellEarned reports whether the last probe of the terminal passed.
func (w *Worker) shellEarned() bool { return w.shellOK.Load() }

// ShellVerified reports whether the terminal probe passed on this computer. It is the check a start repeats.
func (w *Worker) ShellVerified(context.Context) bool { return w.shellEarned() }

// RunShellProbe builds a fixture, starts the real terminal (tmux, the owner's login shell on a PTY, the clean environment) and judges
// what it printed. It returns the failed checks; an empty list is a pass. An error is a probe that could not run, which is no pass
// either. The checks are the ones of a real terminal: a PTY, the folder as the working directory, the account's home, none of the
// program's secrets in the environment, a file written into the folder, and Ctrl+C, Ctrl+Z and fg.
func RunShellProbe(ctx context.Context, host *WorkHost) ([]string, error) {
	if host == nil || host.Shell == nil || host.Shell.Prober == nil || host.Shell.Launcher == nil || host.Shell.Home == nil {
		return nil, errors.New("no terminal probe backend")
	}
	root, err := os.MkdirTemp(host.ProbeRoot, "shprobe-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(root) }() // the probe's own scratch directory under the host's state
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return nil, err
	}
	folder := filepath.Join(root, "folder")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return nil, err
	}
	home, err := host.Shell.Home()
	if err != nil {
		return nil, err
	}
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	marker, id := hex.EncodeToString(raw), "probe"+hex.EncodeToString(raw)
	argv, err := host.Shell.Launcher.ShellArgv(id)
	if err != nil {
		return nil, err
	}
	res, err := host.Shell.Prober.ProbeShell(ctx, ports.ShellProbeSpec{Key: id, Marker: marker, Argv: argv, Dir: folder, ID: id, Home: home})
	if err != nil {
		return nil, err
	}
	failures := orch.EvaluateShellProbe(res.Verdicts, orch.ShellProbeExpect{ID: id, Folder: folder, Home: home})
	if _, err := os.Stat(filepath.Join(folder, "probe-new")); err != nil {
		failures = append(failures, fmt.Sprintf("write_folder: the file is not in the folder (%v)", err))
	}
	return failures, nil
}
