package hostworker

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// pendingJournal is a journal that lists the turns whose end is not proven.
type pendingJournal struct {
	ports.ReceiptJournal
	turns []ports.ProvableTurn
	err   error
}

func (j pendingJournal) MarkTurn(context.Context, string, int64, string) error { return nil }
func (j pendingJournal) TurnGone(context.Context, string, int64) error         { return nil }
func (j pendingJournal) ProvableTurns(context.Context) ([]ports.ProvableTurn, error) {
	return j.turns, j.err
}

// The start sweep removes only what belongs to turns whose end the journal has seen proven: the
// root and the restored copy of an attempt that is still listed stay, a root that still holds an
// attempt CLI folder stays, and what is kept is logged. When the journal cannot list them, all stays.
func TestStartupSweepKeepsRootsAndCopiesOfUnprovenTurns(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sessions := filepath.Join(root, "sessions")
	mk := func(parts ...string) string {
		path := filepath.Join(append([]string{sessions}, parts...)...)
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	unprovenRoot := mk(productReadPrefix+"a-unproven", "work")
	provenRoot := mk(productReadPrefix+"a-proven", "work")
	withFolder := mk(productReadPrefix+"a-folder", "attempts", "0123456789abcdef0123456789abcdef", "cli")
	keptCopy := mk("binding-1", restoredPrefix+"a-unproven", "work")
	goneCopy := mk("binding-1", restoredPrefix+"a-proven", "work")
	all := []string{unprovenRoot, provenRoot, withFolder, keptCopy, goneCopy}

	var logs bytes.Buffer
	w := &Worker{
		cfg: Config{StateRoot: root, Journal: pendingJournal{turns: []ports.ProvableTurn{{AttemptID: "a-unproven"}}}},
		log: slog.New(slog.NewTextHandler(&logs, nil)),
	}
	w.sweepAllRestored(context.Background())
	for path, want := range map[string]bool{unprovenRoot: true, provenRoot: false, withFolder: true, keptCopy: true, goneCopy: false} {
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s: kept = %v, want %v", path, err == nil, want)
		}
	}
	if !strings.Contains(logs.String(), "event="+EventSessionRootsKept) || !strings.Contains(logs.String(), "count=3") || !strings.Contains(logs.String(), "stop_unproven") {
		t.Errorf("the kept roots must be logged: %s", logs.String())
	}

	// A turn this process saw end unproven stays too, whatever the journal lists.
	w.keepAttempt("a-proven")
	mk(productReadPrefix+"a-proven", "work")
	w.sweepAllRestored(context.Background())
	if _, err := os.Stat(provenRoot); err != nil {
		t.Errorf("a turn recorded as unproven in this process lost its root: %v", err)
	}

	// The journal cannot list: nothing is shown to be dead.
	for _, path := range all {
		mk(strings.TrimPrefix(path, sessions+string(filepath.Separator)))
	}
	logs.Reset()
	blind := &Worker{cfg: Config{StateRoot: root, Journal: pendingJournal{err: errors.New("unreadable")}}, log: slog.New(slog.NewTextHandler(&logs, nil))}
	blind.sweepAllRestored(context.Background())
	for _, path := range all {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s removed while no turn could be shown to be dead: %v", path, err)
		}
	}
	if !strings.Contains(logs.String(), "proofs_not_listed") {
		t.Errorf("the reason must be logged: %s", logs.String())
	}
}

// TestStartupSweepRemovesCrashedProductReadRootsWithoutFollowingLinks: a
// product-read home that a crash left behind holds a hard link to the owner's
// login. The start sweep removes that root, never the login or a symlink target.
func TestStartupSweepRemovesCrashedProductReadRootsWithoutFollowingLinks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sessions := filepath.Join(root, "sessions")
	login := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(login, []byte("login"), 0o600); err != nil {
		t.Fatal(err)
	}
	batch := filepath.Join(sessions, productReadPrefix+"attempt-1", "home", ".codex-batch-x")
	if err := os.MkdirAll(batch, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(login, filepath.Join(batch, "auth.json")); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(sessions, "0195f2a4-0000-7000-8000-000000000001", "work")
	if err := os.MkdirAll(kept, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	target := filepath.Join(outside, "target.txt")
	if err := os.WriteFile(target, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(sessions, productReadPrefix+"link")); err != nil {
		t.Fatal(err)
	}

	(&Worker{cfg: Config{StateRoot: root}, log: slog.New(slog.DiscardHandler)}).sweepAllRestored(context.Background())

	for _, gone := range []string{filepath.Join(sessions, productReadPrefix+"attempt-1"), filepath.Join(sessions, productReadPrefix+"link")} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Fatalf("crashed product-read entry survived the sweep: %s: %v", gone, err)
		}
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("binding workspace removed: %v", err)
	}
	if _, err := os.Stat(login); err != nil {
		t.Fatalf("owner login removed through the link: %v", err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("symlink target removed: %v", err)
	}
}
