package codexcli

import (
	"os"
	"path/filepath"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestTheHomeOfATaskSessionIsKeptAndRelinked (IMPL-072 A1; review of 16 November: the owner's Codex turn wrote its sessions into a home that was
// cleared): the private home of a task session stays after the turn with the sessions written into it, the next turn opens the same home, and a
// replaced login of the owner is linked anew instead of the stale one.
func TestTheHomeOfATaskSessionIsKeptAndRelinked(t *testing.T) {
	t.Parallel()
	owner, login := fakeBatchLogin(t)
	env := []string{"HOME=" + owner}
	parent := t.TempDir()
	first, err := prepareTaskHome(parent, env)
	if err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(first.path, "sessions", "rollout-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(session), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(session, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := first.close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(session); err != nil {
		t.Fatalf("the session of the task did not stay: %v", err)
	}
	// The owner logged in again: the File-store file is a new one.
	if err := os.Remove(filepath.Join(login, "auth.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(login, "auth.json"), []byte("new login"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := prepareTaskHome(parent, env)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.close() }()
	if second.path != first.path {
		t.Fatalf("the next turn opened %s, not %s", second.path, first.path)
	}
	src, _ := os.Stat(filepath.Join(login, "auth.json"))
	linked, err := os.Stat(filepath.Join(second.path, "auth.json"))
	if err != nil || !os.SameFile(src, linked) {
		t.Fatalf("the login of the task home is not the owner's current one: %v", err)
	}
	e := New(Config{OwnLogin: true})
	if got := e.TaskCLIHome(ports.Turn{TaskSession: true, Home: parent}); got != filepath.Join(parent, taskHomeName) {
		t.Fatalf("TaskCLIHome = %q", got)
	}
	if got := e.TaskCLIHome(ports.Turn{Home: parent}); got != "" {
		t.Fatalf("a turn without a task session names %q", got)
	}
}
