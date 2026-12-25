package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"runtime"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostfiles"
)

// TestWorkFileStoreAdapterReportsAbsenceAsNoSize: the store of the computer, behind the port of the transfer, tells a file it
// does not hold from a failure, publishes bytes once and reads them back through a descriptor.
func TestWorkFileStoreAdapterReportsAbsenceAsNoSize(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("the store of files works on darwin and linux")
	}
	store, err := hostfiles.OpenStore(hostfiles.Config{Dir: t.TempDir() + "/files"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck // a test store
	a := workFileStore{store: store}
	id := "00000000-0000-4000-8000-0000000000f1"
	if _, ok, err := a.Size(id); err != nil || ok {
		t.Fatalf("an absent file: %v %v", ok, err)
	}
	content := []byte("kept bytes")
	put, err := a.Put(context.Background(), id, bytes.NewReader(content), int64(len(content)))
	sum := sha256.Sum256(content)
	if err != nil || put.Size != int64(len(content)) || put.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("put: %+v %v", put, err)
	}
	if n, ok, err := a.Size(id); err != nil || !ok || n != int64(len(content)) {
		t.Fatalf("size: %d %v %v", n, ok, err)
	}
	f, err := a.Open(id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if got, _ := io.ReadAll(f); !bytes.Equal(got, content) {
		t.Fatalf("read back %q", got)
	}
	// Other bytes under a stored id are the store's refusal, not a silent replacement.
	if _, err := a.Put(context.Background(), id, bytes.NewReader([]byte("another!!!")), 10); !errors.Is(err, hostfiles.ErrIDConflict) {
		t.Fatalf("another content: %v", err)
	}
}
