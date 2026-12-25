package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// workOnTimeout bounds the recording of the owner's choice; it is one small file.
const workOnTimeout = 10 * time.Second

// siteWorkSwitch is the owner's "Turn on" for Work from the site on this computer (IMPL-119, D-221 item 6).
type siteWorkSwitch struct {
	switcher *hostworker.WorkSwitch
	// finish ends the process for a new start; it is set once the process can be ended, and no restart is asked before.
	finish atomic.Pointer[func(int)]
}

// newWorkSwitch builds the switch for a personal computer whose program the shim started from an installed release: only then does the exit
// status 75 mean «start again», in the background service and in a window with `breans start` alike. Any other program has none, and the
// owner turns Work on with `breans work on`.
func newWorkSwitch(cfg config.HostWorkerConfig, layout *personalupdate.Layout, gate *hostworker.Gate, assistant *hostworker.AssistantLoops, sessions hostworker.SessionState, generation func() int64, logger *slog.Logger) *siteWorkSwitch {
	if layout == nil || cfg.PersonalKeyRoot == "" || cfg.SharedKeyRoot != "" || !startedByShim {
		return nil
	}
	s := &siteWorkSwitch{}
	s.switcher = hostworker.NewWorkSwitch(hostworker.WorkSwitchConfig{
		Running: workCoreRequested(os.Args[1:]), Generation: generation, Log: logger,
		Choice: func() (bool, time.Time, error) { return breansWorkChoice(layout.Home) },
		TurnOn: func(ctx context.Context) error { return breansWorkOn(ctx, layout.Home) },
		Restart: func(ctx context.Context, since time.Time) (bool, error) {
			finish := s.finish.Load()
			if finish == nil {
				return false, nil
			}
			return hostworker.ScopeWatch{
				Gate: gate, Assistant: assistant, Sessions: sessions, Unscoped: sessionsUnscopedHere(true), Finish: *finish, Log: logger,
			}.RestartWhenSafe(ctx, since)
		},
	})
	return s
}

// withState adds what the switch can do to the state of the work core the host announces; without a switch the state is as it was.
func (s *siteWorkSwitch) withState(core func() hostworker.WorkCoreState) func() hostworker.WorkCoreState {
	if s == nil {
		return core
	}
	return func() hostworker.WorkCoreState {
		var st hostworker.WorkCoreState
		if core != nil {
			st = core()
		}
		st.CanEnable, st.Enabling = true, s.switcher.Pending()
		return st
	}
}

// breansWorkChoice reads the choice `breans work on|off` keeps (breans.sh, work_on) and when it was last written; no file is a choice
// never made.
func breansWorkChoice(home string) (bool, time.Time, error) {
	path := filepath.Join(home, "computer", "work")
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, time.Time{}, nil
	}
	if err != nil {
		return false, time.Time{}, err
	}
	raw, err := os.ReadFile(path) //nolint:gosec // a fixed file of the program's own home
	if err != nil {
		return false, time.Time{}, err
	}
	return strings.TrimRight(string(raw), "\n") == "on", info.ModTime(), nil
}

// breansWorkOn records the owner's choice with the command that owns it, `breans work on` of the installed release (breans.sh): one place
// writes the file, its folder and its mode. Only the fixed words «work on» are passed.
func breansWorkOn(ctx context.Context, home string) error {
	script := filepath.Join(home, "current", "breans.sh")
	if info, err := os.Stat(script); err != nil || !info.Mode().IsRegular() {
		return errors.Join(errors.New("the installed release has no breans.sh"), err)
	}
	ctx, cancel := context.WithTimeout(ctx, workOnTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", script, "work", "on") //nolint:gosec // the release's own script with two fixed words
	cmd.Env = []string{"BREANS_HOME=" + home, "HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH"), "LANG=C"}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("breans work on: %w: %s", err, strings.TrimSpace(string(out[:min(len(out), 500)])))
	}
	return nil
}
