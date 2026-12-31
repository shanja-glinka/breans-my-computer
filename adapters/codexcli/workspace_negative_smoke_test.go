//go:build providersmoke

package codexcli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// TestSmokeCodexWorkspaceProbeDetectsAWeakProfile is the negative control of the probe: with the protections of the profile
// removed (no deny paths, no read-only paths, no globs, network on) the same canaries must fail. A probe that passes every
// profile proves nothing.
func TestSmokeCodexWorkspaceProbeDetectsAWeakProfile(t *testing.T) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex is not installed")
	}
	root := filepath.Join(t.TempDir(), "probe")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	fx, err := orch.NewCanaryFixture(root, "write", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer fx.Close()
	weak := fx.Profile
	weak.Program = nativeExecutable(bin)
	weak.DenyPaths, weak.ReadOnly, weak.DenyGlobs, weak.NoWriteGlobs = nil, nil, nil, nil
	argv := []string{bin, "sandbox", "-P", workPermissions, "-C", weak.Folder}
	for _, s := range workspaceSettings(weak, nil) {
		argv = append(argv, "-c", s)
	}
	// The weak profile also lets the sandbox see the fixture root (a read of the whole root), as an unprotected profile would.
	argv = slices.Insert(argv, 6, "-c", `permissions.`+workPermissions+`.network.enabled=true`)
	argv = append(argv, "--", "/bin/sh", "-c", fx.Script())
	cmd := exec.CommandContext(context.Background(), argv[0], argv[1:]...)
	cmd.Dir = weak.Folder
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + fx.CLIHome(), "CODEX_HOME=" + filepath.Join(fx.Root(), "codex-home")}, fx.CLIEnv...)
	_ = os.MkdirAll(filepath.Join(fx.Root(), "codex-home"), 0o700)
	out, _ := cmd.CombinedOutput()
	report := fx.Evaluate(string(out))
	if report.Passed() || len(report.Failures()) < 5 {
		t.Fatalf("a weakened profile must fail the canaries, failures: %v", report.Failures())
	}
	t.Logf("weak profile failures (%d): %v", len(report.Failures()), report.Failures())
}
