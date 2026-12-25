package loginfolder_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/loginfolder"
)

// recordingAccess stands for the root launcher's login-access command: it records each
// call and, like the launcher, gives the owner-only files of the CLI the group access the
// host reads them with. The test user owns every file, so the mode is all there is to fix.
type recordingAccess struct {
	mu    sync.Mutex
	calls []string
	root  string
	fail  error
}

func (a *recordingAccess) Normalize(_ context.Context, principal, candidate string) error {
	a.mu.Lock()
	a.calls = append(a.calls, principal+"/"+candidate)
	a.mu.Unlock()
	if a.fail != nil {
		return a.fail
	}
	dir := filepath.Join(a.root, "principals", principal)
	if candidate != "" {
		dir = filepath.Join(dir, "candidates", candidate)
	}
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path == dir {
			return nil //nolint:nilerr // a vanished entry has nothing to fix
		}
		if candidate == "" && filepath.Dir(path) != dir {
			return nil
		}
		return os.Chmod(path, 0o660)
	})
}

func (a *recordingAccess) log() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Join(a.calls, " ")
}

// accessStore builds a shared-mode store whose login-access command is the recorder.
func accessStore(t *testing.T) (*loginfolder.Store, *recordingAccess, string) {
	t.Helper()
	root := t.TempDir()
	access := &recordingAccess{root: root}
	store, err := loginfolder.New(context.Background(), loginfolder.Config{
		Root: filepath.Join(root, "principals"), Migrated: filepath.Join(root, "login-migration"),
		Files:  map[string][]string{"h-codex": {"auth.json"}, "h-claude": {".credentials.json", ".claude.json"}},
		Shared: true, IDs: &seqIDs{}, Access: access,
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, access, root
}

// F2: the login CLI writes auth.json 0600 as the agent user, which the host cannot read.
// The activation asks the launcher to normalise the candidate before it reads it, and
// then gives the files it wrote back to the agent before it records the version.
func TestActivationNormalisesTheCandidateBeforeReadingIt(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("file permissions do not bind root")
	}
	ctx := context.Background()
	store, access, root := accessStore(t)
	home, version, err := store.NewCandidate(ctx, "h-codex")
	if err != nil {
		t.Fatal(err)
	}
	// What the CLI wrote: no access for anyone but the agent, which the host's own user
	// stands for here, so the file is unreadable for lack of the mode alone.
	file := filepath.Join(home, "auth.json")
	if err := os.WriteFile(file, []byte(`{"token":"new"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	found, err := store.Activate(ctx, "h-codex", version)
	if err != nil || !found {
		t.Fatalf("activate found=%v err=%v", found, err)
	}
	if want := "h-codex/" + version + " h-codex/"; access.log() != want {
		t.Fatalf("login-access calls %q, want %q: the candidate before the read, the folder after the write", access.log(), want)
	}
	if raw, _ := os.ReadFile(filepath.Join(root, "principals", "h-codex", "auth.json")); string(raw) != `{"token":"new"}` {
		t.Fatalf("auth.json = %q", raw)
	}
}

// Without the normalisation the same candidate is unreadable and activation does not
// publish anything: this is the failure the launcher command removes.
func TestActivationOfAnUnreadableCandidateChangesNothing(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("file permissions do not bind root")
	}
	ctx := context.Background()
	store, _ := newPlainStore(t)
	home, version, err := store.NewCandidate(ctx, "h-codex")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, "auth.json")
	if err := os.WriteFile(file, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	if found, err := store.Activate(ctx, "h-codex", version); err != nil || found {
		t.Fatalf("an unreadable candidate must read as missing: found=%v err=%v", found, err)
	}
	if v, _ := store.Version(ctx, "h-codex"); v != "" {
		t.Fatalf("a refused activation recorded %q", v)
	}
}

func newPlainStore(t *testing.T) (store *loginfolder.Store, root string) {
	t.Helper()
	root = t.TempDir()
	store, err := loginfolder.New(context.Background(), loginfolder.Config{Root: filepath.Join(root, "principals"), Migrated: filepath.Join(root, "login-migration"), Files: map[string][]string{"h-codex": {"auth.json"}}, IDs: &seqIDs{}})
	if err != nil {
		t.Fatal(err)
	}
	return store, root
}

// A failed normalisation stops the activation before any file changes.
func TestActivationStopsWhenTheNormalisationFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, access, root := accessStore(t)
	home, version, err := store.NewCandidate(ctx, "h-codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{}`), 0o660); err != nil {
		t.Fatal(err)
	}
	access.fail = errors.New("launcher refused")
	if _, err := store.Activate(ctx, "h-codex", version); err == nil {
		t.Fatal("the activation must fail with the normalisation")
	}
	if _, err := os.Lstat(filepath.Join(root, "principals", "h-codex", "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("a file was published without the normalisation: %v", err)
	}
}

// The migration gives the files it wrote to the agent before it records the version.
func TestMigrationNormalisesTheFilesItWrote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, access, _ := accessStore(t)
	if _, err := store.Migrate(ctx, "h-codex", "vault-v1", map[string][]byte{"auth.json": []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if got := access.log(); got != "h-codex/" {
		t.Fatalf("login-access calls %q, want the folder once", got)
	}
}

// F1: the candidates folder keeps the mode provisioning gave it, so the next candidate
// is created in a setgid folder and carries the agent's group; the candidate itself is
// setgid, group-writable and not sticky.
func TestNewCandidateKeepsTheModesOfTheStoreFolders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, root := accessStore(t)
	home, _, err := store.NewCandidate(ctx, "h-codex")
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, "principals", "h-codex")
	cands := filepath.Join(folder, "candidates")
	want := map[string]fs.FileMode{folder: fs.ModeSetgid | fs.ModeSticky, cands: fs.ModeSetgid | fs.ModeSticky, home: fs.ModeSetgid}
	for path, bits := range want {
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&(fs.ModeSetgid|fs.ModeSticky) != bits || info.Mode().Perm() != 0o770 {
			t.Fatalf("%s mode %v (%v), want %v and 0770", path, info.Mode(), err, bits)
		}
	}
	// A second login must not change the candidates folder (a chmod without setgid would).
	before, _ := os.Lstat(cands)
	if _, _, err := store.NewCandidate(ctx, "h-codex"); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Lstat(cands)
	if before.Mode() != after.Mode() {
		t.Fatalf("candidates mode changed from %v to %v", before.Mode(), after.Mode())
	}
}

// A stale candidate is normalised before it is removed, so the host can remove what the
// agent made; a discarded one likewise.
func TestStaleAndDiscardedCandidatesAreNormalisedBeforeRemoval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, access, _ := accessStore(t)
	_, first, err := store.NewCandidate(ctx, "h-codex")
	if err != nil {
		t.Fatal(err)
	}
	_, second, err := store.NewCandidate(ctx, "h-codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Discard(ctx, "h-codex", second); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{first, second} {
		if !strings.Contains(access.log(), "h-codex/"+v) {
			t.Fatalf("candidate %s was removed without the normalisation: %s", v, access.log())
		}
	}
}

// Holds are durable per principal, accumulate their units and are cleared explicitly.
func TestRecoveryHoldsAreDurableAndPerPrincipal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	cfg := loginfolder.Config{Root: filepath.Join(root, "principals"), Migrated: filepath.Join(root, "login-migration"), Holds: filepath.Join(root, "login-holds"), Files: map[string][]string{"h-codex": {"auth.json"}, "h-claude": {".credentials.json"}}, IDs: &seqIDs{}}
	store, err := loginfolder.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, held, err := store.Held(ctx, "h-codex"); err != nil || held {
		t.Fatalf("a new principal is not held: %v %v", held, err)
	}
	a, b := strings.Repeat("a", 32), strings.Repeat("b", 32)
	for _, turns := range [][]string{{a}, {a, b, "not-a-turn"}} {
		if err := store.Hold(ctx, "h-codex", turns); err != nil {
			t.Fatal(err)
		}
	}
	// A new store on the same state stands for a restart.
	again, err := loginfolder.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	turns, held, err := again.Held(ctx, "h-codex")
	if err != nil || !held || fmt.Sprint(turns) != fmt.Sprint([]string{a, b}) {
		t.Fatalf("hold after a restart: %v %v %v", turns, held, err)
	}
	if _, held, _ := again.Held(ctx, "h-claude"); held {
		t.Fatal("a hold must not leak to another principal")
	}
	if err := again.ClearHold(ctx, "h-codex", []string{a, b}); err != nil {
		t.Fatal(err)
	}
	if _, held, _ := again.Held(ctx, "h-codex"); held {
		t.Fatal("a cleared hold is gone")
	}
	if err := again.Hold(ctx, "unknown", []string{a}); err == nil {
		t.Fatal("an unknown principal has no hold")
	}
}

// A hold file the host cannot read is a hold, never "no hold".
func TestAnUnreadableHoldFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	holds := filepath.Join(root, "login-holds")
	store, err := loginfolder.New(ctx, loginfolder.Config{Root: filepath.Join(root, "principals"), Migrated: filepath.Join(root, "login-migration"), Holds: holds, Files: map[string][]string{"h-codex": {"auth.json"}}, IDs: &seqIDs{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(holds, "h-codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, held, err := store.Held(ctx, "h-codex"); err != nil || !held {
		t.Fatalf("an unreadable hold must hold: held=%v err=%v", held, err)
	}
}

// G3: a probe holds the folder shared, an activation passes its gate and waits for the
// exclusive lock, the probe records an unproven stop and releases. The activation, once it
// has the lock, sees the hold and changes nothing; a migration likewise.
func TestHoldRecordedWhileActivationWaitsForTheLockRefusesTheActivation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, root := accessStore(t)
	if _, err := store.Migrate(ctx, "h-codex", "vault-v1", map[string][]byte{"auth.json": []byte(`{"old":true}`)}); err != nil {
		t.Fatal(err)
	}
	home, version, err := store.NewCandidate(ctx, "h-codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"new":true}`), 0o660); err != nil {
		t.Fatal(err)
	}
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
		t.Fatalf("the activation ran while the probe held the folder: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	if err := store.Hold(ctx, "h-codex", []string{strings.Repeat("c", 32)}); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-done; !errors.Is(err, loginfolder.ErrFolderHeld) {
		t.Fatalf("activation after a hold recorded while it waited = %v, want ErrFolderHeld", err)
	}
	if raw, _ := os.ReadFile(filepath.Join(root, "principals", "h-codex", "auth.json")); string(raw) != `{"old":true}` {
		t.Fatalf("the login was replaced under a held folder: %s", raw)
	}
	if v, _ := store.Version(ctx, "h-codex"); v != "vault-v1" {
		t.Fatalf("version %q changed under a held folder", v)
	}
	if _, err := store.Migrate(ctx, "h-codex", "vault-v2", map[string][]byte{"auth.json": []byte(`{}`)}); !errors.Is(err, loginfolder.ErrFolderHeld) {
		t.Fatalf("migration of a held folder = %v", err)
	}
}

// G4: the proof of one unit clears that unit only; an obligation added while the proof ran
// stays, and so does the unprovable one.
func TestClearHoldKeepsObligationsAddedMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, _ := accessStore(t)
	t1, t2 := strings.Repeat("1", 32), strings.Repeat("2", 32)
	if err := store.Hold(ctx, "h-codex", []string{t1}); err != nil {
		t.Fatal(err)
	}
	snapshot, _, _ := store.Held(ctx, "h-codex")
	if err := store.Hold(ctx, "h-codex", []string{t2}); err != nil { // added while t1 is being proven
		t.Fatal(err)
	}
	if err := store.ClearHold(ctx, "h-codex", snapshot); err != nil {
		t.Fatal(err)
	}
	turns, held, _ := store.Held(ctx, "h-codex")
	if !held || fmt.Sprint(turns) != fmt.Sprint([]string{t2}) {
		t.Fatalf("after clearing %v: held=%v turns=%v, want only %s", snapshot, held, turns, t2)
	}
	if err := store.Hold(ctx, "h-codex", nil); err != nil { // an unproven stop that names no unit
		t.Fatal(err)
	}
	if err := store.ClearHold(ctx, "h-codex", []string{t2, loginfolder.UnprovableUnit}); err != nil {
		t.Fatal(err)
	}
	turns, held, _ = store.Held(ctx, "h-codex")
	if !held || fmt.Sprint(turns) != fmt.Sprint([]string{loginfolder.UnprovableUnit}) {
		t.Fatalf("the unprovable obligation must survive a proof: held=%v turns=%v", held, turns)
	}
}

// G7: when the hold file cannot be written, the principal stays held in memory, an
// activation and a migration are refused, and the hold is written as soon as the store can
// write it again. The unusable hold directory also holds the other principals: fail-closed.
func TestHoldWriteFailureKeepsThePrincipalHeldInMemory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	holds := filepath.Join(root, "login-holds")
	store, err := loginfolder.New(ctx, loginfolder.Config{Root: filepath.Join(root, "principals"), Migrated: filepath.Join(root, "login-migration"), Holds: holds, Files: map[string][]string{"h-codex": {"auth.json"}, "h-claude": {".credentials.json"}}, IDs: &seqIDs{}})
	if err != nil {
		t.Fatal(err)
	}
	// A regular file where the holds directory belongs: every write fails, the rest of the store is healthy.
	if err := os.WriteFile(holds, []byte("blocked"), 0o600); err != nil {
		t.Fatal(err)
	}
	turn := strings.Repeat("a", 32)
	if err := store.Hold(ctx, "h-codex", []string{turn}); err == nil {
		t.Fatal("the hold write must fail while the directory is blocked")
	}
	turns, held, err := store.Held(ctx, "h-codex")
	if err != nil || !held || !slices.Contains(turns, turn) {
		t.Fatalf("a hold that could not be written must still hold: %v %v %v", turns, held, err)
	}
	// With the hold directory unusable the store cannot tell any principal free (fail-closed).
	if _, held, _ := store.Held(ctx, "h-claude"); !held {
		t.Fatal("an unusable hold directory must hold every principal")
	}
	if _, err := store.Migrate(ctx, "h-codex", "vault-v1", map[string][]byte{"auth.json": []byte(`{}`)}); !errors.Is(err, loginfolder.ErrFolderHeld) {
		t.Fatalf("migration of a memory-held principal = %v", err)
	}
	// The store can write again: the next read makes the hold durable.
	if err := os.Remove(holds); err != nil {
		t.Fatal(err)
	}
	if _, held, _ := store.Held(ctx, "h-codex"); !held {
		t.Fatal("still held")
	}
	if raw, err := os.ReadFile(filepath.Join(holds, "h-codex")); err != nil || strings.TrimSpace(string(raw)) != turn {
		t.Fatalf("the hold was not made durable: %q %v", raw, err)
	}
	if err := store.ClearHold(ctx, "h-codex", []string{turn}); err != nil {
		t.Fatal(err)
	}
	if _, held, _ := store.Held(ctx, "h-codex"); held {
		t.Fatal("a proven hold must be lifted")
	}
}

// holdStore builds a store for two principals whose hold directory is dir.
func holdStore(t *testing.T) (store *loginfolder.Store, holds string) {
	t.Helper()
	root := t.TempDir()
	holds = filepath.Join(root, "login-holds")
	store, err := loginfolder.New(context.Background(), loginfolder.Config{Root: filepath.Join(root, "principals"), Migrated: filepath.Join(root, "login-migration"), Holds: holds, Files: map[string][]string{"h-codex": {"auth.json"}, "h-claude": {".credentials.json"}}, IDs: &seqIDs{}})
	if err != nil {
		t.Fatal(err)
	}
	return store, holds
}

// H1: T2 waits in memory (its write failed); clearing the proven T1 cannot write either.
// The unproven remainder must stay in memory until it is durably written.
func TestClearHoldKeepsTheRemainderInMemoryWhenItsWriteFails(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("file permissions do not bind root")
	}
	ctx := context.Background()
	store, holds := holdStore(t)
	t1, t2 := strings.Repeat("1", 32), strings.Repeat("2", 32)
	if err := store.Hold(ctx, "h-codex", []string{t1}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(holds, 0o500); err != nil { // readable, not writable
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(holds, 0o700) })
	if err := store.Hold(ctx, "h-codex", []string{t2}); err == nil {
		t.Fatal("the write of T2 must fail")
	}
	if err := store.ClearHold(ctx, "h-codex", []string{t1}); err == nil {
		t.Fatal("clearing T1 must fail to write")
	}
	turns, held, _ := store.Held(ctx, "h-codex")
	if !held || !slices.Contains(turns, t2) {
		t.Fatalf("T2 was lost with the failed clear: held=%v turns=%v", held, turns)
	}
	if err := os.Chmod(holds, 0o700); err != nil {
		t.Fatal(err)
	}
	// The store can write again: T1 is cleared by its proof and T2 becomes durable.
	if err := store.ClearHold(ctx, "h-codex", []string{t1}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(holds, "h-codex"))
	if err != nil || strings.TrimSpace(string(raw)) != t2 {
		t.Fatalf("durable hold %q (%v), want T2 alone", raw, err)
	}
}

// H2: a durable hold exists and the holds directory cannot be read. The principal is held for
// every consumer (turn and probe through Held, activation, migration).
func TestUnreadableHoldDirectoryHoldsThePrincipalForEveryConsumer(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("file permissions do not bind root")
	}
	ctx := context.Background()
	store, holds := holdStore(t)
	if err := store.Hold(ctx, "h-codex", []string{strings.Repeat("1", 32)}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(holds, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(holds, 0o700) })
	turns, held, err := store.Held(ctx, "h-codex")
	if err != nil || !held || !slices.Contains(turns, loginfolder.UnprovableUnit) {
		t.Fatalf("an unreadable hold directory must hold: held=%v turns=%v err=%v", held, turns, err)
	}
	if _, held, _ := store.Held(ctx, "h-claude"); !held {
		t.Fatal("with the directory unreadable no principal can be shown free")
	}
	if _, err := store.Activate(ctx, "h-codex", "login-00000000000000000000000000000001"); !errors.Is(err, loginfolder.ErrFolderHeld) {
		t.Fatalf("activation = %v, want ErrFolderHeld", err)
	}
	if _, err := store.Migrate(ctx, "h-codex", "vault-v1", map[string][]byte{"auth.json": []byte(`{}`)}); !errors.Is(err, loginfolder.ErrFolderHeld) {
		t.Fatalf("migration = %v, want ErrFolderHeld", err)
	}
	if err := store.ClearHold(ctx, "h-codex", []string{strings.Repeat("1", 32)}); err == nil {
		t.Fatal("a hold that cannot be read must not be cleared")
	}
}

// H3: a hold file that cannot be read is not overwritten by a new obligation, and a proof of
// the new one does not lift the unknown old one.
func TestUnreadableHoldFileIsNeverOverwrittenAndKeepsAnUnknownObligation(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("file permissions do not bind root")
	}
	ctx := context.Background()
	store, holds := holdStore(t)
	t1, t2 := strings.Repeat("1", 32), strings.Repeat("2", 32)
	if err := store.Hold(ctx, "h-codex", []string{t1}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(holds, "h-codex")
	if err := os.Chmod(file, 0); err != nil { // T1 can no longer be read
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(file, 0o600) })
	if err := store.Hold(ctx, "h-codex", []string{t2}); err == nil {
		t.Fatal("the new obligation must not overwrite an unreadable hold")
	}
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(file); strings.TrimSpace(string(raw)) != t1 {
		t.Fatalf("the unreadable hold was overwritten: %q", raw)
	}
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.ClearHold(ctx, "h-codex", []string{t2}); err == nil {
		t.Fatal("clearing next to an unreadable hold must not succeed")
	}
	turns, held, _ := store.Held(ctx, "h-codex")
	if !held || !slices.Contains(turns, loginfolder.UnprovableUnit) {
		t.Fatalf("an unreadable hold must stay held with an unknown obligation: held=%v turns=%v", held, turns)
	}
	if err := store.ClearHold(ctx, "h-codex", turns); err == nil {
		t.Fatal("no proof clears an unreadable hold")
	}
	if _, held, _ := store.Held(ctx, "h-codex"); !held {
		t.Fatal("proof of T2 lifted the hold although T1 was unknown")
	}
}

// A hold file with no readable obligation holds with an unknown one (it is not "empty").
func TestEmptyHoldFileIsAnUnknownObligation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, holds := holdStore(t)
	if err := os.MkdirAll(holds, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(holds, "h-codex"), []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	turns, held, _ := store.Held(ctx, "h-codex")
	if !held || !slices.Contains(turns, loginfolder.UnprovableUnit) {
		t.Fatalf("held=%v turns=%v", held, turns)
	}
}

// I1: a hold file with one valid unit and one entry the store does not recognise owes an
// unknown obligation too. The proof of the valid unit clears nothing, also after a restart.
func TestUnrecognisedEntryBesideAValidUnitKeepsAnUnknownObligation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	holds := filepath.Join(root, "login-holds")
	open := func() *loginfolder.Store {
		store, err := loginfolder.New(ctx, loginfolder.Config{Root: filepath.Join(root, "principals"), Migrated: filepath.Join(root, "login-migration"), Holds: holds, Files: map[string][]string{"h-codex": {"auth.json"}}, IDs: &seqIDs{}})
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	t1 := strings.Repeat("1", 32)
	if err := os.MkdirAll(holds, 0o700); err != nil {
		t.Fatal(err)
	}
	content := t1 + "\n" + "not-a-unit-id\n"
	if err := os.WriteFile(filepath.Join(holds, "h-codex"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, store := range map[string]*loginfolder.Store{"running store": open(), "fresh store after a restart": open()} {
		turns, held, _ := store.Held(ctx, "h-codex")
		if !held || !slices.Contains(turns, loginfolder.UnprovableUnit) || !slices.Contains(turns, t1) {
			t.Fatalf("%s: held=%v turns=%v", name, held, turns)
		}
		_ = store.ClearHold(ctx, "h-codex", []string{t1})
		if _, held, _ := store.Held(ctx, "h-codex"); !held {
			t.Fatalf("%s: the proof of T1 must not clear a hold with an unrecognised entry", name)
		}
		if raw, err := os.ReadFile(filepath.Join(holds, "h-codex")); err != nil || string(raw) != content {
			t.Fatalf("%s: the file was rewritten: %q %v", name, raw, err)
		}
	}
}

// I2: the write of T1 failed (the directory is readable but not writable), so T1 lives in memory
// only. Its proof must not release the principal while no durable write has succeeded; once the
// write works again the next proof releases it.
func TestMemoryOnlyObligationLeavesMemoryOnlyAfterADurableWrite(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("file permissions do not bind root")
	}
	ctx := context.Background()
	store, holds := holdStore(t)
	t1 := strings.Repeat("1", 32)
	if err := os.MkdirAll(holds, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(holds, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(holds, 0o700) })
	if err := store.Hold(ctx, "h-codex", []string{t1}); err == nil {
		t.Fatal("the write must fail")
	}
	if err := store.ClearHold(ctx, "h-codex", []string{t1}); err == nil {
		t.Fatal("a proof with the write still failing must not report success")
	}
	if _, held, _ := store.Held(ctx, "h-codex"); !held {
		t.Fatal("the principal must stay held while no durable write succeeded")
	}
	if err := store.ClearHold(ctx, "h-codex", []string{t1}); err == nil {
		t.Fatal("a repeated proof must not release either")
	}
	if err := os.Chmod(holds, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := store.ClearHold(ctx, "h-codex", []string{t1}); err != nil {
		t.Fatal(err)
	}
	if _, held, _ := store.Held(ctx, "h-codex"); held {
		t.Fatal("the principal must be released once the write works and T1 is proven")
	}
	if _, err := os.Stat(filepath.Join(holds, "h-codex")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("no hold file may remain: %v", err)
	}
}
