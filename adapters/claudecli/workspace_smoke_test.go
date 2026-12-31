//go:build providersmoke

package claudecli_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
)

// smokeReadRoots are the toolchain roots this system has, as the program itself names them.
func smokeReadRoots() []string {
	roots := []string{"/opt/homebrew", "/usr/local"}
	return slices.DeleteFunc(roots, func(path string) bool {
		_, err := os.Stat(path)
		return err != nil
	})
}

// smokeRunner starts the real binary without any launcher.
type smokeRunner struct{}

func (smokeRunner) Resolve(name string) (ports.Binary, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return ports.Binary{}, err
	}
	return ports.Binary{Path: path, Digest: "smoke"}, nil
}

func (smokeRunner) Run(ctx context.Context, p ports.Process) ([]byte, error) {
	return processhost.Run(ctx, processhost.Config{Command: p.Argv, Grace: time.Second, MaxOutput: 8 << 20, MaxRSSKB: 4 << 20, Env: p.Env, Dir: p.Dir}, p.Stdin)
}

// TestSmokeClaudeWorkspaceProbe runs the conformance canaries of the Work folder profile in the installed Claude Code's real sandbox
// (the real Claude Code with a scripted local endpoint; run with -tags providersmoke): no model is called and no login is read. Every canary must pass in both folder modes.
func TestSmokeClaudeWorkspaceProbe(t *testing.T) {
	if _, err := (smokeRunner{}).Resolve("claude"); err != nil {
		t.Skip("codex is not installed")
	}
	cli := claudecli.New(claudecli.Config{Bin: "claude", Runner: smokeRunner{}, OwnLogin: true, AllowVersion: true, Bare: true, Env: []string{"PATH=" + os.Getenv("PATH")}})
	for _, mode := range []string{"read", "write"} {
		t.Run(mode, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "probe")
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			report, err := cli.ProbeWorkspace(context.Background(), root, mode, smokeReadRoots())
			if err != nil {
				t.Fatalf("probe: %v", err)
			}
			for _, r := range report.Results {
				verdict := "PASS"
				if !r.Pass() {
					verdict = "FAIL"
				}
				t.Logf("%-4s %-24s want=%-7s got=%-7s %s", verdict, r.Name, r.Want, r.Got, r.Skipped)
			}
			t.Logf("notes: %s", strings.Join(report.Notes, " "))
			if !report.Passed() {
				t.Fatalf("canaries failed: %v", report.Failures())
			}
		})
	}
}
