package transferjournal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// TestFailedParentSyncIsRetriedBeforeTheEntry fails the sync of the journal folder once, after the transfer folder was
// created. The first Put returns the error and writes no entry. The retry finds the transfer folder already there, and
// it must sync the journal folder again before it writes anything beneath it.
func TestFailedParentSyncIsRetriedBeforeTheEntry(t *testing.T) {
	root := filepath.Join(t.TempDir(), "journal")
	j, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sum := sha256.Sum256([]byte("binding\x00ref-sync"))
	transfer, item := uuid.NewString(), hex.EncodeToString(sum[:])
	entry := Entry{State: "completed", Fence: 2, SHA256: strings.Repeat("a", 64), Size: 9}

	var synced []string
	failed := false
	j.syncFolder = func(dir string) error {
		synced = append(synced, dir)
		if dir == root && !failed {
			failed = true
			return errors.New("injected parent sync failure")
		}
		return syncDir(dir)
	}

	if err := j.Put(ctx, transfer, item, "import", entry); err == nil {
		t.Fatal("first Put succeeded although the parent sync failed")
	}
	if _, ok, err := j.Get(ctx, transfer, item, "import"); err != nil || ok {
		t.Fatalf("entry visible after a failed sync: ok=%v err=%v", ok, err)
	}

	synced = nil
	if err := j.Put(ctx, transfer, item, "import", entry); err != nil {
		t.Fatalf("retry Put: %v", err)
	}
	if len(synced) == 0 || synced[0] != root {
		t.Fatalf("retry did not sync the journal folder first: synced %v", synced)
	}
	got, ok, err := j.Get(ctx, transfer, item, "import")
	if err != nil || !ok || got != entry {
		t.Fatalf("entry after retry = %+v ok=%v err=%v, want %+v", got, ok, err, entry)
	}
}
