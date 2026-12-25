//go:build claudepin

package claudecli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

// TestPinnedClaudeProfileDoesNotRunUserPromptHook is the local check that decides whether the host may
// declare cross_person_safe_v1 for Claude (D-92 item 8). It runs on any CLI version of the supported range
// (D-172 item 4) and skips on any other binary. A UserPromptSubmit hook in an owner settings folder must run for a plain turn
// (positive control) and must not run for a profile-required turn. Only the marker file decides; the API
// call may fail without a login. Run it with: go test -tags claudepin -run PinnedClaudeProfile ./adapters/claudecli/
//
// Managed (policy) hooks are not a case here. The adapter refuses a profile turn while a managed settings source
// may declare hooks (managedHooksRefusal in managed_settings.go, tested without root in managed_settings_test.go),
// because the disableAllHooks setting of --settings does not reach them in 2.1.293. TODO: a managed-hook case
// that must fail the profile run needs a managed path (/Library/Application Support/ClaudeCode or /etc/claude-code)
// that only root can write. Add it only in a root-run environment; this non-root check does not require it.
func TestPinnedClaudeProfileDoesNotRunUserPromptHook(t *testing.T) {
	bin, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is not installed")
	}
	version, err := exec.Command(bin, "--version").Output()
	if err != nil || !clisupport.IsRunnable(clisupport.Claude, strings.Fields(string(version) + " ")[0]) {
		t.Skipf("claude %q is outside the supported range %s", strings.TrimSpace(string(version)), clisupport.RangeOf(clisupport.Claude).Spec())
	}
	t.Logf("claude %s", strings.TrimSpace(string(version)))
	root := t.TempDir()
	marker := filepath.Join(root, "hook-ran")
	config := filepath.Join(root, "config")
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := map[string]any{"hooks": map[string]any{"UserPromptSubmit": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "touch " + marker}}}}}}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "settings.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(root, "profile.json")
	if err := os.WriteFile(profile, []byte(`{"disableAllHooks":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, append([]string{"-p", "--tools", "", "--permission-mode", "dontAsk"}, args...)...)
		cmd.Dir = root
		cmd.Env = []string{"HOME=" + root, "CLAUDE_CONFIG_DIR=" + config, "PATH=" + os.Getenv("PATH")}
		cmd.Stdin = strings.NewReader("ping")
		_ = cmd.Run() // a failed API call is expected without a login; only the marker matters
	}
	run()
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("positive control failed: the UserPromptSubmit hook did not run for a plain turn, so the check is inconclusive")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	run("--setting-sources", "", "--settings", profile)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the UserPromptSubmit hook ran for a profile-required turn: Claude must not be declared")
	}
}
