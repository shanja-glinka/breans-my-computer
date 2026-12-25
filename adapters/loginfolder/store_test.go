package loginfolder

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// sequenceIDs is a deterministic id generator shaped like the production UUIDs.
type sequenceIDs struct{ n int }

func (s *sequenceIDs) NewID() (string, error) {
	s.n++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", s.n), nil
}

// newTestStore builds the login folders of two principals under a fresh root.
func newTestStore(t *testing.T, shared bool) (store *Store, root string) {
	t.Helper()
	root = t.TempDir()
	var err error
	store, err = New(context.Background(), Config{Root: filepath.Join(root, "principals"), Migrated: filepath.Join(root, "login-migration"), Files: map[string][]string{"h-codex": {"auth.json", "extra.json"}, "h-claude": {".credentials.json", ".claude.json"}}, Shared: shared, IDs: &sequenceIDs{}})
	if err != nil {
		t.Fatal(err)
	}
	return store, root
}

// candidateWith opens a candidate of principal and writes its files into it.
func candidateWith(t *testing.T, store *Store, principal string, files map[string]string) (home, version string) {
	t.Helper()
	home, version, err := store.NewCandidate(context.Background(), principal)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(home, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home, version
}

// The store keeps its rules for files, versions, candidates and migration; each
// case states one rule as its name.
func TestLoginFolderStoreRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{name: "shared login files are group readable whatever the umask", run: func(t *testing.T) {
			store, root := newTestStore(t, true)
			if _, err := store.Migrate(ctx, "h-codex", "vault-v1", map[string][]byte{"auth.json": []byte(`{}`)}); err != nil {
				t.Fatal(err)
			}
			for name, want := range map[string]os.FileMode{"auth.json": 0o660, recordFile: 0o600} {
				info, err := os.Stat(filepath.Join(root, "principals", "h-codex", name))
				if err != nil || info.Mode().Perm() != want {
					t.Fatalf("%s mode %v (%v), want %v: the record is host-only, the auth file group-shared", name, info.Mode().Perm(), err, want)
				}
			}
		}},
		{name: "private login files are owner only", run: func(t *testing.T) {
			store, root := newTestStore(t, false)
			if _, err := store.Migrate(ctx, "h-codex", "vault-v1", map[string][]byte{"auth.json": []byte(`{}`)}); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(filepath.Join(root, "principals", "h-codex", "auth.json"))
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("auth.json mode %v (%v), want 0600", info.Mode().Perm(), err)
			}
		}},
		{name: "migration writes once and keeps the vault version", run: func(t *testing.T) {
			store, _ := newTestStore(t, false)
			moved, err := store.Migrate(ctx, "h-codex", "vault-version-1", map[string][]byte{"auth.json": []byte(`{"from":"vault"}`)})
			if err != nil || !moved {
				t.Fatalf("first migration moved=%v err=%v", moved, err)
			}
			if v, err := store.Version(ctx, "h-codex"); err != nil || v != "vault-version-1" {
				t.Fatalf("migrated version %q (%v), want the vault's own", v, err)
			}
			moved, err = store.Migrate(ctx, "h-codex", "vault-version-2", map[string][]byte{"auth.json": []byte(`{"from":"older"}`)})
			if err != nil || moved {
				t.Fatalf("second migration must not overwrite: moved=%v err=%v", moved, err)
			}
			if v, _ := store.Version(ctx, "h-codex"); v != "vault-version-1" {
				t.Fatalf("version after the second migration %q", v)
			}
		}},
		{name: "an incomplete generation is refused and writes nothing", run: func(t *testing.T) {
			store, root := newTestStore(t, false)
			if _, err := store.Migrate(ctx, "h-codex", "vault-v1", map[string][]byte{"extra.json": []byte(`{}`)}); err == nil {
				t.Fatal("a generation without its required file must be refused")
			}
			if _, err := os.Stat(filepath.Join(root, "principals", "h-codex", recordFile)); err == nil {
				t.Fatal("a refused migration wrote a record")
			}
		}},
		{name: "an unknown principal has no login folder", run: func(t *testing.T) {
			store, _ := newTestStore(t, false)
			if _, err := store.Home(ctx, "unknown"); err == nil {
				t.Fatal("an unknown principal must have no login folder")
			}
		}},
		{name: "the version is the id of the activated candidate", run: func(t *testing.T) {
			store, _ := newTestStore(t, false)
			_, version := candidateWith(t, store, "h-codex", map[string]string{"auth.json": `{"new":true}`})
			if _, err := store.Activate(ctx, "h-codex", version); err != nil {
				t.Fatal(err)
			}
			if v, _ := store.Version(ctx, "h-codex"); v != version || !regexp.MustCompile(`^login-[0-9a-f]{32}$`).MatchString(v) {
				t.Fatalf("version %q, want the candidate id %q", v, version)
			}
		}},
		{name: "a candidate is created inside the principal folder", run: func(t *testing.T) {
			store, root := newTestStore(t, false)
			home, version := candidateWith(t, store, "h-codex", nil)
			want := filepath.Join(root, "principals", "h-codex", candidatesDir, version)
			if home != want {
				t.Fatalf("candidate home %q, want %q", home, want)
			}
		}},
		{name: "an optional auth file the candidate lacks is removed on activation", run: func(t *testing.T) {
			store, root := newTestStore(t, false)
			if _, err := store.Migrate(ctx, "h-claude", "v1", map[string][]byte{".credentials.json": []byte("old"), ".claude.json": []byte("old")}); err != nil {
				t.Fatal(err)
			}
			_, version := candidateWith(t, store, "h-claude", map[string]string{".credentials.json": "new"})
			if _, err := store.Activate(ctx, "h-claude", version); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(root, "principals", "h-claude", ".claude.json")); !os.IsNotExist(err) {
				t.Fatalf("the optional file of the old login must not survive: %v", err)
			}
		}},
	} {
		t.Run(tc.name, tc.run)
	}
}

// A failure while the auth files are replaced leaves the principal with no login:
// the record was cleared first, so no mixed login can answer an old envelope.
func TestActivationNeverLeavesAMixedLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, root := newTestStore(t, false)
	if _, err := store.Migrate(ctx, "h-claude", "v1", map[string][]byte{".credentials.json": []byte("old"), ".claude.json": []byte("old")}); err != nil {
		t.Fatal(err)
	}
	if v, _ := store.Version(ctx, "h-claude"); v != "v1" {
		t.Fatalf("precondition: version %q", v)
	}
	// Removing the optional file fails: it is a non-empty directory now.
	if err := os.Remove(filepath.Join(root, "principals", "h-claude", ".claude.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "principals", "h-claude", ".claude.json", "stuck"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, version := candidateWith(t, store, "h-claude", map[string]string{".credentials.json": "new"})
	if _, err := store.Activate(ctx, "h-claude", version); err == nil {
		t.Fatal("activation must fail when an old optional file cannot be removed")
	}
	if v, err := store.Version(ctx, "h-claude"); err != nil || v != "" {
		t.Fatalf("after a failed activation the folder must hold no login, got %q (%v)", v, err)
	}
	if raw, _ := os.ReadFile(filepath.Join(root, "principals", "h-claude", ".credentials.json")); string(raw) != "new" {
		t.Fatalf("the test must reach the mixed state it guards: %q", raw)
	}
}

// A quota probe holds the folder shared: an activation of the same principal waits
// for it, so the probe cannot refresh the old token over the new login.
func TestActivationWaitsForAProbeHoldOfTheFolder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := newTestStore(t, false)
	_, version := candidateWith(t, store, "h-codex", map[string]string{"auth.json": "new"})
	release, err := store.Share(ctx, "h-codex")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := store.Activate(ctx, "h-codex", version)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("activation ran while a probe held the folder: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// zeroCandidate is a well-formed candidate version that nothing has created.
const zeroCandidate = "login-00000000000000000000000000000000"

// A planted link where the candidates folder belongs is refused: no candidate is
// created through it, and the link's target stays as it was.
func TestNewCandidateNeverWritesThroughAPlantedCandidatesLink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, root := newTestStore(t, false)
	if _, err := store.Home(ctx, "h-codex"); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "principals", "h-codex", candidatesDir)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.NewCandidate(ctx, "h-codex"); err == nil {
		t.Fatal("a candidates link must be refused")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the link target was written through: %v (%v)", entries, err)
	}
}

// A planted candidate link is removed as a link: the store does not descend into its
// target when it clears the candidates folder, and it is never activated.
func TestCandidateLinksAreRemovedOrRefusedWithoutTouchingTheirTargets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, root := newTestStore(t, false)
	if _, err := store.Migrate(ctx, "h-codex", "vault-v1", map[string][]byte{"auth.json": []byte("kept")}); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	cands := filepath.Join(root, "principals", "h-codex", candidatesDir)
	if err := os.Mkdir(cands, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(cands, zeroCandidate)); err != nil {
		t.Fatal(err)
	}

	t.Run("a planted candidate link is removed, its target kept", func(t *testing.T) {
		if _, _, err := store.NewCandidate(ctx, "h-codex"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(cands, zeroCandidate)); !os.IsNotExist(err) {
			t.Fatalf("the planted link survived: %v", err)
		}
		if raw, err := os.ReadFile(filepath.Join(outside, "keep.txt")); err != nil || string(raw) != "keep" {
			t.Fatalf("the link target was touched: %q (%v)", raw, err)
		}
	})

	t.Run("a planted candidate link is never activated", func(t *testing.T) {
		if err := os.Symlink(outside, filepath.Join(cands, zeroCandidate)); err != nil {
			t.Fatal(err)
		}
		found, err := store.Activate(ctx, "h-codex", zeroCandidate)
		if err != nil || found {
			t.Fatalf("a link must not activate: found=%v err=%v", found, err)
		}
		if v, _ := store.Version(ctx, "h-codex"); v != "vault-v1" {
			t.Fatalf("the login changed on a refused link: %q", v)
		}
		if raw, _ := os.ReadFile(filepath.Join(root, "principals", "h-codex", "auth.json")); string(raw) != "kept" {
			t.Fatalf("auth.json changed: %q", raw)
		}
	})
}

// The migration marker is written first (F7): a marker that cannot be written aborts the
// migration before any auth file or record is published, and a later start retries it.
func TestMigrationWithoutItsMarkerPublishesNothingAndIsRetried(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, root := newTestStore(t, false)
	folder := filepath.Join(root, "principals", "h-codex")
	// Replace writes the marker through this temporary name; a non-empty directory there
	// makes exactly that write fail.
	blocker := filepath.Join(root, "login-migration", ".h-codex.tmp")
	if err := os.MkdirAll(filepath.Join(blocker, "stuck"), 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"auth.json": []byte(`{"from":"vault"}`)}
	if _, err := store.Migrate(ctx, "h-codex", "vault-v1", files); err == nil {
		t.Fatal("the marker write must fail")
	}
	for _, name := range []string{"auth.json", recordFile} {
		if _, err := os.Lstat(filepath.Join(folder, name)); !os.IsNotExist(err) {
			t.Fatalf("%s was published although the marker failed: %v", name, err)
		}
	}
	if need, err := store.NeedsMigration(ctx, "h-codex"); err != nil || !need {
		t.Fatalf("a principal whose marker failed must need the migration again: %v (%v)", need, err)
	}
	if err := os.RemoveAll(blocker); err != nil {
		t.Fatal(err)
	}
	moved, err := store.Migrate(ctx, "h-codex", "vault-v1", files)
	if err != nil || !moved {
		t.Fatalf("retry moved=%v err=%v", moved, err)
	}
	if v, err := store.Version(ctx, "h-codex"); err != nil || v != "vault-v1" {
		t.Fatalf("version after the retry %q (%v)", v, err)
	}
}

// A failure after the marker leaves no login and is never retried: the next start must not
// import the retired login over a newer one the agent may since have deleted the record of.
func TestMigrationFailureAfterTheMarkerIsNotRetriedOverANewerLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, root := newTestStore(t, false)
	folder := filepath.Join(root, "principals", "h-codex")
	if _, err := store.Home(ctx, "h-codex"); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(folder, "."+recordFile+".tmp")
	if err := os.MkdirAll(filepath.Join(blocker, "stuck"), 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"auth.json": []byte(`{"from":"vault"}`)}
	if _, err := store.Migrate(ctx, "h-codex", "vault-v1", files); err == nil {
		t.Fatal("the record write must fail")
	}
	if need, err := store.NeedsMigration(ctx, "h-codex"); err != nil || need {
		t.Fatalf("after a marker the retired vault must not be imported again: need=%v (%v)", need, err)
	}
	if v, _ := store.Version(ctx, "h-codex"); v != "" {
		t.Fatalf("a failed migration must show no login, got %q", v)
	}
	if moved, err := store.Migrate(ctx, "h-codex", "vault-v1", files); err != nil || moved {
		t.Fatalf("the second migration must not run: moved=%v err=%v", moved, err)
	}
}

// An activation records the new version even over an older vault login: a folder with
// a record never needs the migration again, so the vault cannot overwrite it.
func TestActivatedFolderNeverNeedsTheVaultAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := newTestStore(t, false)
	_, version := candidateWith(t, store, "h-codex", map[string]string{"auth.json": "new"})
	if found, err := store.Activate(ctx, "h-codex", version); err != nil || !found {
		t.Fatalf("activate found=%v err=%v", found, err)
	}
	if need, err := store.NeedsMigration(ctx, "h-codex"); err != nil || need {
		t.Fatalf("an activated folder needs no migration: %v (%v)", need, err)
	}
}

// TestActivatedFolderWhoseRecordIsDeletedIsNotMigrated: the agent can delete a login record
// inside its folder. The host marker outside the folder still says the folder was recorded,
// so the vault login never overwrites the live one (T-R1).
func TestActivatedFolderWhoseRecordIsDeletedIsNotMigrated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, root := newTestStore(t, false)
	_, version := candidateWith(t, store, "h-codex", map[string]string{"auth.json": `{"new":true}`})
	if found, err := store.Activate(ctx, "h-codex", version); err != nil || !found {
		t.Fatalf("activate found=%v err=%v", found, err)
	}
	if err := os.Remove(filepath.Join(root, "principals", "h-codex", recordFile)); err != nil {
		t.Fatal(err)
	}
	if need, err := store.NeedsMigration(ctx, "h-codex"); err != nil || need {
		t.Fatalf("a folder with a host marker must not need the vault: %v (%v)", need, err)
	}
	if moved, err := store.Migrate(ctx, "h-codex", "vault-v1", map[string][]byte{"auth.json": []byte(`{"from":"vault"}`)}); err != nil || moved {
		t.Fatalf("migration must not run over a recorded folder: moved=%v err=%v", moved, err)
	}
	if raw, _ := os.ReadFile(filepath.Join(root, "principals", "h-codex", "auth.json")); string(raw) != `{"new":true}` {
		t.Fatalf("the vault overwrote the live login: %s", raw)
	}
	if _, err := os.Stat(filepath.Join(root, "login-migration", "h-codex")); err != nil {
		t.Fatalf("the migration marker must sit outside the folder: %v", err)
	}
}

// plantUnremovable leaves an entry inside dir that the test user cannot remove: a
// subfolder with no write permission, holding a file. It skips when the user is root,
// since permissions do not bind root.
func plantUnremovable(t *testing.T, dir string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("file permissions do not bind root")
	}
	stuck := filepath.Join(dir, "stuck")
	if err := os.MkdirAll(stuck, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stuck, "file"), []byte("left by the CLI"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stuck, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stuck, 0o700) })
}

// newLoggedStore builds a store for h-codex whose warnings go to the returned buffer.
func newLoggedStore(t *testing.T) (store *Store, root string, logs *bytes.Buffer) {
	t.Helper()
	root = t.TempDir()
	logs = &bytes.Buffer{}
	store, err := New(context.Background(), Config{Root: filepath.Join(root, "principals"), Migrated: filepath.Join(root, "login-migration"), Files: map[string][]string{"h-codex": {"auth.json"}}, IDs: &sequenceIDs{}, Log: slog.New(slog.NewTextHandler(logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return store, root, logs
}

// A stale candidate the host cannot remove never blocks a new login: it is logged with a
// fixed reason and skipped, and the new candidate gets a fresh id (T-R2).
func TestStaleCandidateThatCannotBeRemovedNeverBlocksALogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, root, logs := newLoggedStore(t)
	cands := filepath.Join(root, "principals", "h-codex", candidatesDir)
	if err := os.MkdirAll(cands, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(cands, zeroCandidate)
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	plantUnremovable(t, stale)
	home, version, err := store.NewCandidate(ctx, "h-codex")
	if err != nil {
		t.Fatalf("a stale candidate blocked the login: %v", err)
	}
	if version == zeroCandidate || !strings.HasSuffix(home, version) {
		t.Fatalf("the new candidate must have a fresh id: %q %q", home, version)
	}
	if _, err := os.Stat(stale); err != nil {
		t.Fatalf("the unremovable candidate is left as it is: %v", err)
	}
	if !strings.Contains(logs.String(), "reason=candidate_cleanup_failed") || strings.Contains(logs.String(), root) {
		t.Fatalf("the skipped candidate must be logged with a fixed reason and no path: %s", logs.String())
	}
	if _, _, err := store.NewCandidate(ctx, "h-codex"); err != nil {
		t.Fatalf("a second login was blocked: %v", err)
	}
}

// Discard of an unremovable candidate returns nil and logs the fixed reason: the failed
// login that left it never blocks the principal (round 7).
func TestUnremovableCandidateIsDiscardedWithoutError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, logs := newLoggedStore(t)
	home, version, err := store.NewCandidate(ctx, "h-codex")
	if err != nil {
		t.Fatal(err)
	}
	plantUnremovable(t, home)
	if err := store.Discard(ctx, "h-codex", version); err != nil {
		t.Fatalf("an unremovable candidate must not fail the discard: %v", err)
	}
	if _, err := os.Stat(home); err != nil {
		t.Fatalf("the unremovable candidate is left as it is: %v", err)
	}
	if !strings.Contains(logs.String(), "reason=candidate_cleanup_failed") {
		t.Fatalf("the skipped discard must be logged: %s", logs.String())
	}
}

// Activation does not fail over the cleanup of the candidate it spent (T-R2).
func TestUnremovableCandidateDoesNotFailActivation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, logs := newLoggedStore(t)
	home, version, err := store.NewCandidate(ctx, "h-codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"new":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	plantUnremovable(t, home)
	found, err := store.Activate(ctx, "h-codex", version)
	if err != nil || !found {
		t.Fatalf("activation failed over a cleanup: found=%v err=%v", found, err)
	}
	if v, _ := store.Version(ctx, "h-codex"); v != version {
		t.Fatalf("version %q, want %q", v, version)
	}
	if !strings.Contains(logs.String(), "reason=candidate_cleanup_failed") {
		t.Fatalf("the failed cleanup must be logged: %s", logs.String())
	}
}
