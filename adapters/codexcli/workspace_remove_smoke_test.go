package codexcli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// TestSmokeCodexWorkspaceRemovalIsWhatTheEnvironmentLayerSays: what the tools of a turn can remove in a writable folder, measured on the
// real sandbox. Files are removed in the folder; directories are removed in $TMPDIR. Removing or renaming a directory inside the folder is
// refused while the profile holds a "**" deny pattern (Codex 0.169.0 on macOS; a profile with no such pattern removes them) — the
// environment layer of a turn tells the agent exactly this (workadmission.workspaceLine). Found by the live run of 16 November 2026: the
// tests of a team left sixty temporary directories in the project and the acceptance could not pass. The refusals are logged, not
// asserted: the day the CLI stops refusing, the sentence of the layer is to be shortened.
func TestSmokeCodexWorkspaceRemovalIsWhatTheEnvironmentLayerSays(t *testing.T) {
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
	ws := fx.Profile
	ws.Program = nativeExecutable(bin)
	argv := []string{bin, "sandbox", "-P", workPermissions, "-C", ws.Folder}
	for _, s := range workspaceSettings(ws, nil) {
		argv = append(argv, "-c", s)
	}
	script := strings.Join([]string{
		"step() { name=$1; shift; if \"$@\" 2>err; then echo \"$name=ok\"; else echo \"$name=FAIL $(cat err)\"; fi; }",
		"step mkdir_plain mkdir plain", "step rmdir_plain rmdir plain",
		"step mkdir_dot mkdir .test-abc", "step touch_in_dot touch .test-abc/f", "step rm_in_dot rm .test-abc/f", "step rmdir_dot rmdir .test-abc",
		"step touch_file touch file", "step rm_file rm file",
		"step mkdir_mv mkdir mv-a", "step mv_dir mv mv-a mv-b", "step mv_file_into sh -c 'touch g && mv g mv-a/ 2>/dev/null || mv g mv-b/'",
		"step tmp_mkdir mkdir \"$TMPDIR/t1\"", "step tmp_touch touch \"$TMPDIR/t1/f\"", "step tmp_rm_r rm -r \"$TMPDIR/t1\"", "step tmp_mktemp sh -c 'd=$(mktemp -d \"$TMPDIR/x.XXXXXX\") && rmdir \"$d\"'",
		"step mkdir_tree mkdir -p tree/sub", "step touch_tree touch tree/sub/f", "step rm_tree rm -r tree",
		"rm -f err",
	}, "\n")
	argv = append(argv, "--", "/bin/sh", "-c", script)
	cmd := exec.CommandContext(context.Background(), argv[0], argv[1:]...)
	cmd.Dir = ws.Folder
	tmp := filepath.Join(ws.Session, "tmp")
	_ = os.MkdirAll(tmp, 0o700)
	cmd.Env = append([]string{"TMPDIR=" + tmp, "PATH=" + os.Getenv("PATH"), "HOME=" + fx.CLIHome(), "CODEX_HOME=" + filepath.Join(fx.Root(), "codex-home")}, fx.CLIEnv...)
	_ = os.MkdirAll(filepath.Join(fx.Root(), "codex-home"), 0o700)
	out, _ := cmd.CombinedOutput()
	t.Logf("%s", out)
	promised := map[string]bool{"mkdir_plain": true, "mkdir_dot": true, "touch_in_dot": true, "rm_in_dot": true, "touch_file": true, "rm_file": true, "tmp_mkdir": true, "tmp_touch": true, "tmp_rm_r": true, "tmp_mktemp": true}
	for line := range strings.SplitSeq(string(out), "\n") {
		name, outcome, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || !strings.HasPrefix(outcome, "FAIL") {
			continue
		}
		if promised[name] {
			t.Errorf("%s", line)
		} else {
			t.Logf("refused in the folder, as the environment layer says: %s", line)
		}
	}
	if !strings.Contains(string(out), "rm_tree=") {
		t.Fatalf("the script did not run to its end")
	}
}
