package telegramclient

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/gotd/td/session"
)

// newTestStorage returns a session storage over a fresh state directory.
func newTestStorage(t *testing.T) (s *sessionStorage, dir string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "telegram")
	return &sessionStorage{
		dir:    dir,
		path:   filepath.Join(dir, "session.sealed"),
		sealer: fakeSealer{},
		log:    discardLog(),
	}, dir
}

func TestSessionStorageRoundTripIsPrivate(t *testing.T) {
	s, dir := newTestStorage(t)
	ctx := context.Background()
	if err := s.StoreSession(ctx, []byte(`{"Version":2}`)); err != nil {
		t.Fatalf("StoreSession: %v", err)
	}
	got, err := s.LoadSession(ctx)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if string(got) != `{"Version":2}` {
		t.Errorf("round trip: got %q", got)
	}
	fi, err := os.Stat(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("session file mode %v, want 0600", fi.Mode().Perm())
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Errorf("session folder mode %v, want 0700", di.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "session.sealed" {
		t.Errorf("no temporary file may be left behind, got %d entries", len(entries))
	}
}

func TestSessionStorageOverwriteReplacesContent(t *testing.T) {
	s, _ := newTestStorage(t)
	ctx := context.Background()
	if err := s.StoreSession(ctx, []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := s.StoreSession(ctx, []byte("second")); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadSession(ctx)
	if err != nil || string(got) != "second" {
		t.Errorf("overwrite: got %q, %v", got, err)
	}
}

func TestSessionStorageMissingFileIsLoggedOut(t *testing.T) {
	s, _ := newTestStorage(t)
	if _, err := s.LoadSession(context.Background()); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("missing file: want session.ErrNotFound, got %v", err)
	}
}

func TestSessionStorageTamperedFileIsLoggedOut(t *testing.T) {
	s, _ := newTestStorage(t)
	ctx := context.Background()
	if err := s.StoreSession(ctx, []byte("secret-session")); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	raw[0] ^= 0xff
	if err := os.WriteFile(s.path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	plain, err := s.LoadSession(ctx)
	if !errors.Is(err, session.ErrNotFound) {
		t.Errorf("tampered file: want session.ErrNotFound, got %v", err)
	}
	if plain != nil {
		t.Errorf("tampered file must return no content")
	}
}

func TestSessionStorageRefusesSymbolicLink(t *testing.T) {
	s, dir := newTestStorage(t)
	ctx := context.Background()
	if err := s.StoreSession(ctx, []byte("real")); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "elsewhere.sealed")
	raw, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, s.path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := s.LoadSession(ctx); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("symbolic link: want session.ErrNotFound, got %v", err)
	}
	_ = dir
}

func TestSessionStorageRemove(t *testing.T) {
	s, _ := newTestStorage(t)
	ctx := context.Background()
	if err := s.StoreSession(ctx, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := s.remove(); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(s.path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("file must be gone, stat err %v", err)
	}
	if err := s.remove(); err != nil {
		t.Errorf("removing a missing session is not an error: %v", err)
	}
}
