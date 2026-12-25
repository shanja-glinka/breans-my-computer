package worksession_test

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

// TestLiveOwnLoginShowsTheSignedInPrompt is a manual check of owner model 4
// on a developer's own computer: a real Codex or Claude session started the
// way a personal machine starts it (owner's HOME and config, no lease, no
// session home) shows the CLI of the already signed-in user, not its login
// screen. Nothing is typed, so no model is asked. Run with
// WORKSESSION_LIVE_EXECUTOR=codex|claude; it skips otherwise.
func TestLiveOwnLoginShowsTheSignedInPrompt(t *testing.T) {
	executor := os.Getenv("WORKSESSION_LIVE_EXECUTOR")
	if executor == "" {
		t.Skip("set WORKSESSION_LIVE_EXECUTOR=codex|claude on a computer signed in to that CLI")
	}
	bin, err := exec.LookPath(executor)
	if err != nil {
		t.Skip(executor + " is not installed")
	}
	dir, err := os.MkdirTemp("/tmp", "bwl")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir) //nolint:errcheck // test cleanup
	tm := newTmuxIn(t, dir)
	// TestMain handles the same agent-shell subcommand as a personal host.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	l := worksession.Launcher{Real: true, Personal: true, Self: self, Codex: bin, Claude: bin, Briefs: tm.Briefs()}
	key := "e1b2c3d4e5f6a7b8"
	launch, err := l.Launch(ws1.StartArgs{Key: key, Executor: executor, Task: "not typed", Profile: "read"}, dir, "/home", "")
	if err != nil {
		t.Fatal(err)
	}
	// The owner's own environment, as cmd/hostworker ownLoginEnv passes it.
	env := []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8"}
	for _, name := range []string{"HOME", "USER", "XDG_CONFIG_HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR"} {
		if v := os.Getenv(name); v != "" {
			env = append(env, name+"="+v)
		}
	}
	ctx := context.Background()
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: key, Dir: dir, Argv: launch.Argv, Env: env, Cols: 120, Rows: 40}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tm.Stop(ctx, key) }()
	time.Sleep(8 * time.Second)
	screen, err := tm.Capture(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	text := string(screen)
	for _, login := range []string{"Sign in with ChatGPT", "Provide your own API key", "Select login method", "Log in with", "Welcome to Claude Code"} {
		if strings.Contains(text, login) {
			t.Fatalf("the %s session shows its login screen (%q)", executor, login)
		}
	}
	// A fresh folder: Claude asks to trust it, Codex shows its prompt. The
	// queued task is never typed here, so no model is asked.
	readiness, err := tm.Readiness(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	want := ports.InputReady
	if executor == "claude" {
		want = ports.InputQuestion
	}
	if readiness != want {
		t.Fatalf("readiness of a fresh %s session = %d, want %d", executor, readiness, want)
	}
	if trusted := os.Getenv("WORKSESSION_LIVE_TRUSTED_DIR"); trusted != "" {
		key2 := "f1b2c3d4e5f6a7b8"
		if err := tm.Start(ctx, ports.WorkSessionSpec{Key: key2, Dir: trusted, Argv: launch.Argv, Env: env, Cols: 120, Rows: 40}); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tm.Stop(ctx, key2) }()
		time.Sleep(8 * time.Second)
		if r, err := tm.Readiness(ctx, key2); err != nil || r != ports.InputReady {
			t.Fatalf("a trusted folder is not ready for input (%d, %v)", r, err)
		}
	}
}

func newTmuxIn(t *testing.T, dir string) *worksession.Tmux {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	tm, err := worksession.New(worksession.Config{Bin: "tmux", StateDir: dir + "/tmux", Env: []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "HOME=" + os.Getenv("HOME")}})
	if err != nil {
		t.Fatal(err)
	}
	return tm
}
