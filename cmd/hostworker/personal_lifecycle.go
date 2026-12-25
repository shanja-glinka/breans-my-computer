package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// exitStatus ends the worker with an exit status instead of an error: 75 asks the shim to start the program again after an
// update (IMPL-059 B15c). It is returned only after the shutdown order, so main exits with it at once.
type exitStatus int

// Error describes the exit status; it is never printed as a failure.
func (e exitStatus) Error() string {
	return fmt.Sprintf("exit status %d", int(e))
}

// lockWorker takes the exclusive lock of state/worker.lock for the life of the worker (IMPL-059 B15c). A second worker on
// the same computer is refused, and the updater uses the same lock to decide between a switch and a request.
func lockWorker(layout personalupdate.Layout) (*personalupdate.Lock, error) {
	lock, free, err := layout.State().TryLock("worker.lock")
	if err != nil {
		return nil, fmt.Errorf("lock state/worker.lock: %w", err)
	}
	if !free {
		return nil, errors.New("another worker of this computer holds state/worker.lock")
	}
	return lock, nil
}

// programStatus returns the update status for the registration and every poll: the status that the updater recorded. Updates
// cannot be switched off, so the status has no disabled state of its own (IMPL-084, D-191); it returns nil when nothing is
// known, so the Orchestrator keeps what it knows.
func programStatus(st personalupdate.State) func() *ports.ProgramStatus {
	return func() *ports.ProgramStatus {
		s, err := st.Status()
		if err != nil || s == nil {
			return nil
		}
		return &ports.ProgramStatus{State: s.State, Reason: s.Reason, Since: s.Since}
	}
}

// runningVersion returns the name of the version directory (<label>-<serial>) that holds the running executable, with the
// links resolved. The confirmation applies only to that release (IMPL-059 B15c).
func runningVersion() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find the program: %w", err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return "", fmt.Errorf("find the program: %w", err)
	}
	return filepath.Base(filepath.Dir(exe)), nil
}

// liveVersions returns the references of the confirmation: the version directories that live work sessions run from.
// A nil session host runs none, which the method reports as known.
func liveVersions(ws *hostworker.WorkSessions) personalupdate.References {
	return func(ctx context.Context) ([]string, bool, error) {
		return ws.LiveVersions(ctx)
	}
}

// commandsInUse returns what the cleanup of the CLI copies must not remove: the command line of every process of this computer, a work
// session that outlived a restart in tmux among them, and the CLIs this worker is configured with, as written and with their links resolved.
func commandsInUse(cfg config.HostWorkerConfig) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		out, err := exec.CommandContext(ctx, "ps", "-axww", "-o", "command=").Output()
		if err != nil {
			return nil, fmt.Errorf("list the processes: %w", err)
		}
		used := strings.Split(string(out), "\n")
		for _, bin := range []string{cfg.ClaudeBin, cfg.CodexBin} {
			used = append(used, bin)
			if path, err := exec.LookPath(bin); err == nil {
				if target, err := filepath.EvalSymlinks(path); err == nil {
					used = append(used, target)
				}
			}
		}
		return used, nil
	}
}

// startPersonalUpdates starts the two loops of a personal computer's update (IMPL-059 B15c): the background check on its
// schedule, and the safe moment that switches to a staged release. finish asks the process to end with the exit status
// after the shutdown order; the safe moment calls it once.
func startPersonalUpdates(loops *hostworker.Loops, wake <-chan struct{}, layout personalupdate.Layout, gate *hostworker.Gate, assistant *hostworker.AssistantLoops, sessions hostworker.SessionState, unscoped bool, finish func(int), logger *slog.Logger) error {
	keys, err := builtinKeys()
	if err != nil {
		return err
	}
	loops.Go(func(ctx context.Context) {
		hostworker.AutoCheck{
			Wake: wake,
			// A deferred payload returns its retry time, so that the next attempt comes at that time and not at the periodic one.
			Check: func(ctx context.Context) (time.Time, error) {
				out, err := personalupdate.Updater{Layout: layout, Builtin: keys, Feed: httpFeed}.Execute(ctx, false)
				var retryAt time.Time
				if out.Kind == personalupdate.OutcomeDeferred {
					retryAt = out.Until
				}
				if err != nil {
					return retryAt, err
				}
				logger.InfoContext(ctx, "background update check", slog.String("outcome", out.Kind))
				return retryAt, nil
			},
			Log: logger,
		}.Run(ctx)
	})
	loops.Go(func(ctx context.Context) {
		hostworker.SafeMoment{Layout: layout.WithActivationKeys(keys), Gate: gate, Assistant: assistant, Sessions: sessions, Unscoped: unscoped, Finish: finish, Log: logger}.Run(ctx)
	})
	return nil
}

// sessionsUnscoped reports whether the work sessions of this worker cannot be scoped while it runs under a systemd unit
// (IMPL-059 B15c). Then a server ends with the unit's exit or restart, which would end the sessions, so no release may
// switch while sessions live. A foreground run has no unit and is not affected; a scoped host is not affected either.
// getenv reads the environment and cgroup is the content of /proc/self/cgroup (empty off Linux).
func sessionsUnscoped(goos string, personal, scoped bool, getenv func(string) string, cgroup string) bool {
	if goos != "linux" || !personal || scoped {
		return false
	}
	return getenv("INVOCATION_ID") != "" || strings.Contains(cgroup, ".service")
}

// sessionsUnscopedHere reports sessionsUnscoped for this process: it reads the cgroup of the process on Linux.
func sessionsUnscopedHere(personal bool) bool {
	cgroup := ""
	if runtime.GOOS == "linux" {
		if raw, err := os.ReadFile("/proc/self/cgroup"); err == nil {
			cgroup = string(raw)
		}
	}
	return sessionsUnscoped(runtime.GOOS, personal, personalScopeLauncher() != "", os.Getenv, cgroup)
}

// startAssistantSessions ties both the sessions and their cleanup to the worker lifetime.
// A release or scope change stops the loops without cancelling the parent signal context.
func startAssistantSessions(loops *hostworker.Loops, assistant *hostworker.AssistantLoops, logger *slog.Logger) error {
	if err := assistant.Start(loops.Context()); err != nil {
		loops.Stop()
		return fmt.Errorf("assistant sessions: %w", errors.Join(err, assistant.Close()))
	}
	loops.Go(func(ctx context.Context) {
		<-ctx.Done()
		if err := assistant.Close(); err != nil {
			logger.WarnContext(context.WithoutCancel(ctx), "assistant sessions not closed", slog.Any("error", err))
		}
	})
	return nil
}
