package loginfolder_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/loginfolder"
)

// TestLoginFolderContract is the adapter's contract on the real filesystem, through
// its exported API only: a candidate is made inside the principal's folder, activated
// into it, and reported as the version; a discarded candidate leaves nothing behind.
func TestLoginFolderContract(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "principals")
	store, err := loginfolder.New(ctx, loginfolder.Config{Root: root, Migrated: filepath.Join(filepath.Dir(root), "login-migration"), Files: map[string][]string{"viena-codex": {"auth.json"}}, IDs: &seqIDs{}})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := store.Version(ctx, "viena-codex"); err != nil || v != "" {
		t.Fatalf("a new folder has no login: %q (%v)", v, err)
	}
	home, version, err := store.NewCandidate(ctx, "viena-codex")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "viena-codex", "candidates", version); home != want {
		t.Fatalf("candidate home %q, want %q", home, want)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"token":"new"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if found, err := store.Activate(ctx, "viena-codex", version); err != nil || !found {
		t.Fatalf("activate found=%v err=%v", found, err)
	}
	if v, err := store.Version(ctx, "viena-codex"); err != nil || v != version {
		t.Fatalf("active version %q (%v), want %q", v, err, version)
	}
	folder, err := store.Home(ctx, "viena-codex")
	if err != nil || folder != filepath.Join(root, "viena-codex") {
		t.Fatalf("login folder %q (%v)", folder, err)
	}
	if raw, _ := os.ReadFile(filepath.Join(folder, "auth.json")); string(raw) != `{"token":"new"}` {
		t.Fatalf("activation did not replace the auth file: %s", raw)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("an activated candidate is spent: %v", err)
	}
	discarded, _, err := store.NewCandidate(ctx, "viena-codex")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(discarded); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.NewCandidate(ctx, "unknown"); err == nil {
		t.Fatal("an unknown principal has no candidate")
	}
}

// TestRefreshInsideTheFolderKeepsVersionAndUnrelatedFiles: the CLI refreshes its login in
// the folder during a turn; the version does not change, unrelated files stay, and only an
// activation replaces the auth file.
func TestRefreshInsideTheFolderKeepsVersionAndUnrelatedFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	store, err := loginfolder.New(ctx, loginfolder.Config{Root: filepath.Join(base, "principals"), Migrated: filepath.Join(base, "login-migration"), Files: map[string][]string{"viena-codex": {"auth.json"}}, IDs: &seqIDs{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Migrate(ctx, "viena-codex", "old", map[string][]byte{"auth.json": []byte(`{"token":"old"}`)}); err != nil {
		t.Fatal(err)
	}
	home, err := store.Home(ctx, "viena-codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"token":"refreshed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "sessions", "journal.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, _ := store.Version(ctx, "viena-codex"); v != "old" {
		t.Fatalf("a refresh inside the folder must not change the version: %q", v)
	}
	if _, err := os.Stat(filepath.Join(home, "sessions", "journal.jsonl")); err != nil {
		t.Fatalf("unrelated folder files must stay: %v", err)
	}
}
