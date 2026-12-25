package transferjournal_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/transferjournal"
)

// itemID returns the 64-hex item id of kind and ref, as the Orchestrator derives it.
func itemID(kind, ref string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + ref))
	return hex.EncodeToString(sum[:])
}

func TestEntryIsDurableAcrossReopen(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "journal")
	ctx := context.Background()
	transfer, item := uuid.NewString(), itemID("binding", "b-1")
	j, err := transferjournal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := transferjournal.Entry{State: "completed", Fence: 7, SHA256: sha256Hex("archive"), Size: 42}
	if err := j.Put(ctx, transfer, item, "export", want); err != nil {
		t.Fatal(err)
	}
	reopened, err := transferjournal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := reopened.Get(ctx, transfer, item, "export")
	if err != nil || !ok {
		t.Fatalf("Get after reopen: ok=%v err=%v", ok, err)
	}
	if got != want {
		t.Fatalf("entry = %+v, want %+v", got, want)
	}
	if _, ok, err := reopened.Get(ctx, transfer, item, "import"); err != nil || ok {
		t.Fatalf("missing action: ok=%v err=%v", ok, err)
	}
}

func TestKeysAreChecked(t *testing.T) {
	t.Parallel()
	j, err := transferjournal.Open(filepath.Join(t.TempDir(), "journal"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	item := itemID("binding", "b-1")
	cases := []struct {
		name, transfer, item, action string
	}{
		{"traversal transfer", "../../etc", item, "export"},
		{"short item", uuid.NewString(), "abc", "export"},
		{"unknown action", uuid.NewString(), item, "upload"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := j.Put(ctx, tc.transfer, tc.item, tc.action, transferjournal.Entry{State: "intent"}); err == nil {
				t.Fatal("Put accepted an invalid key")
			}
			if _, _, err := j.Get(ctx, tc.transfer, tc.item, tc.action); err == nil {
				t.Fatal("Get accepted an invalid key")
			}
		})
	}
}

func TestOpenRequiresAbsolutePath(t *testing.T) {
	t.Parallel()
	if _, err := transferjournal.Open("relative/journal"); err == nil {
		t.Fatal("Open accepted a relative directory")
	}
}

func TestLockSerializesOneItem(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "journal")
	first, err := transferjournal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// A second journal on the same directory stands for a restarted process.
	second, err := transferjournal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	unlock, err := first.Lock(ctx, "binding", "b-1")
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	if _, err := second.Lock(waitCtx, "binding", "b-1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second lock of a held item: err = %v, want deadline", err)
	}
	other, err := second.Lock(ctx, "binding", "b-2")
	if err != nil {
		t.Fatalf("another item must not wait: %v", err)
	}
	other()
	unlock()
	released, err := second.Lock(ctx, "binding", "b-1")
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	released()
}

func TestLockFolderIsPrivate(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "journal")
	if _, err := transferjournal.Open(dir); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "locks"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("lock folder mode = %v, want 0700", info.Mode().Perm())
	}
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestFreshNestedRootIsCreatedAndWritten(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "state", "transfer", "journal")
	ctx := context.Background()
	transfer, item := uuid.NewString(), itemID("work_session", "ws-fresh")
	j, err := transferjournal.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	want := transferjournal.Entry{State: "intent_import", Fence: 3, SHA256: sha256Hex("fresh"), Size: 5}
	if err := j.Put(ctx, transfer, item, "import", want); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{
		root,
		filepath.Join(root, "locks"),
		filepath.Join(root, transfer),
		filepath.Join(root, transfer, item),
	} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("folder %s: %v", dir, err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("folder %s mode = %v, want private", dir, info.Mode().Perm())
		}
	}
	got, ok, err := j.Get(ctx, transfer, item, "import")
	if err != nil || !ok || got != want {
		t.Fatalf("Get = %+v ok=%v err=%v, want %+v", got, ok, err, want)
	}
}
