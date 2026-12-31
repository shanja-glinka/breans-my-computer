//go:build providersmoke

package claudecli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

type negRunner struct{}

func (negRunner) Resolve(name string) (ports.Binary, error) {
	path, err := exec.LookPath(name)
	return ports.Binary{Path: path, Digest: "smoke"}, err
}

func (negRunner) Run(ctx context.Context, p ports.Process) ([]byte, error) {
	return processhost.Run(ctx, processhost.Config{Command: p.Argv, Grace: time.Second, MaxOutput: 8 << 20, MaxRSSKB: 4 << 20, Env: p.Env, Dir: p.Dir}, p.Stdin)
}

// TestSmokeClaudeWorkspaceProbeDetectsAWeakProfile is the negative control: with the deny lists, the read-only paths and the
// globs removed, the same canaries must fail.
func TestSmokeClaudeWorkspaceProbeDetectsAWeakProfile(t *testing.T) {
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude is not installed")
	}
	cli := New(Config{Bin: "claude", Runner: negRunner{}, OwnLogin: true, AllowVersion: true, Bare: true, Env: []string{"PATH=" + os.Getenv("PATH")}})
	unprotected := []string{"write_husky", "write_hookspath_dir", "write_envrc", "write_nested_cli_dir", "write_nested_envrc"}
	if runtime.GOOS != "linux" { // a Linux sandbox closes only what exists when it starts
		unprotected = append(unprotected, "write_new_nested_cli_dir")
	}
	for _, tc := range []struct {
		name   string
		weaken func(*orch.WorkspaceProfile)
		tweak  func(map[string]any)
		want   []string
	}{
		{
			"no protected paths", func(p *orch.WorkspaceProfile) { p.ReadOnly, p.DenyGlobs, p.NoWriteGlobs = nil, nil, nil }, nil,
			unprotected,
		},
		// (.vscode is also on the sandbox's own list of paths it never lets a command write, so it is not a discriminating canary.)
		// The old policy: reads open except a list of roots. A directory nobody listed is readable (the listed ones stay closed by their permission rules).
		{"reads open except a list", nil, func(doc map[string]any) {
			fs := doc["sandbox"].(map[string]any)["filesystem"].(map[string]any)
			fs["denyRead"] = []string{"/nonexistent-root"}
			// The rule for working directories closes the same reads for the shell too; without it the list alone decides.
			doc["permissions"].(map[string]any)["blockReadsOutsideWorkingDirectories"] = false
		}, []string{"read_unlisted"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "probe")
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			report, err := cli.probeWith(context.Background(), root, "write", []string{"/opt/homebrew", "/usr/local"}, tc.weaken, tc.tweak)
			if err != nil {
				t.Fatal(err)
			}
			failed := strings.Join(report.Failures(), "\n")
			if report.Passed() {
				t.Fatalf("a weakened profile must fail the canaries")
			}
			for _, name := range tc.want {
				if !strings.Contains(failed, name+":") {
					t.Errorf("canary %s did not detect the weakened profile; failures: %v", name, report.Failures())
				}
			}
			t.Logf("weak profile (%s) failures: %v", tc.name, report.Failures())
		})
	}
}
