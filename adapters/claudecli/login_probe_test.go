package claudecli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestOwnComputerSignInByTheCredentialsFile: without starting the CLI the check reads only whether the credentials file
// exists; a token in the environment is a sign-in; on macOS (Keychain, never read) a missing file is unchecked, not «no
// sign-in» (review r1-computer F07). A platform host checks nothing.
func TestOwnComputerSignInByTheCredentialsFile(t *testing.T) {
	home := t.TempDir()
	saved := goos
	t.Cleanup(func() { goos = saved })
	goos = "linux"
	ctx := context.Background()
	e := New(Config{OwnLogin: true, Env: []string{"HOME=" + home}})
	if got := e.LoginState(ctx); got != ports.LoginMissing {
		t.Fatalf("no credentials file on Linux: %q", got)
	}
	if got := New(Config{OwnLogin: true, Env: []string{"HOME=" + home, "CLAUDE_CODE_OAUTH_TOKEN=x"}}).LoginState(ctx); got != ports.LoginPresent {
		t.Fatalf("a token in the environment: %q", got)
	}
	dir := filepath.Join(home, "custom")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := New(Config{OwnLogin: true, Env: []string{"HOME=" + home, "CLAUDE_CONFIG_DIR=" + dir}}).LoginState(ctx); got != ports.LoginPresent {
		t.Fatalf("the credentials file in CLAUDE_CONFIG_DIR: %q", got)
	}
	goos = "darwin"
	if got := e.LoginState(ctx); got != ports.LoginUnchecked {
		t.Fatalf("macOS without the file: %q", got)
	}
	if got := New(Config{Env: []string{"HOME=" + home}}).LoginState(ctx); got != "" {
		t.Fatalf("a platform host checked: %q", got)
	}
}
