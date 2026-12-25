//go:build providersmoke

package worksession_test

import (
	"context"
	"os"
	"os/exec"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// TestSmokeWorkShellProbe runs the probe of the terminal of a work by the real path: tmux, the login shell of the user running the test, a
// PTY and the clean environment (run with -tags providersmoke; no model is called and no login is read). It is skipped, with the reason,
// where tmux is missing. A failed check names itself: no PTY, another folder, a secret of the program in the shell, a folder that cannot
// be written, or Ctrl+C, Ctrl+Z or fg that do not work.
func TestSmokeWorkShellProbe(t *testing.T) {
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is not installed: the terminal probe needs it")
	}
	state, err := os.MkdirTemp("", "wsp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(state) })
	launcher := worksession.NewShellLauncher(worksession.ShellLauncherConfig{Env: os.Environ()})
	host := &hostworker.WorkHost{ProbeRoot: t.TempDir(), Shell: &hostworker.ShellProbeBackend{
		Prober: worksession.NewShellProber(tmux, state), Launcher: launcher,
		Home: func() (string, error) { a, err := launcher.Account(); return a.Home, err },
	}}
	failures, err := hostworker.RunShellProbe(context.Background(), host)
	if err != nil {
		t.Fatalf("probe could not run: %v", err)
	}
	if len(failures) > 0 {
		t.Fatalf("the terminal probe failed: %v", failures)
	}
}
