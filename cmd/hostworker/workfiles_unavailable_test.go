package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostfiles"
)

// TestAStoreThatCannotBeCreatedIsUnavailableNotFatal: a state root that does not let the process make the directory of the store
// gives "unavailable" (the host runs without the files of a Work), while a store that is supported and opens is not unavailable.
// A shared worker stopped whole on this error on 16 November 2026.
func TestAStoreThatCannotBeCreatedIsUnavailableNotFatal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	closed := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(closed, 0o500); err != nil {
		t.Fatal(err)
	}
	_, err := hostfiles.OpenStore(hostfiles.Config{Dir: filepath.Join(closed, workFilesDirName)})
	if errors.Is(err, hostfiles.ErrUnsupported) {
		t.Skip("the platform has no store")
	}
	if err == nil || !storeUnavailable(err) {
		t.Fatalf("a directory that cannot be made must be told as unavailable, got %v", err)
	}
	open := filepath.Join(t.TempDir(), workFilesDirName)
	store, err := hostfiles.OpenStore(hostfiles.Config{Dir: open})
	if err != nil || storeUnavailable(err) {
		t.Fatalf("a store that opens is not unavailable: %v", err)
	}
	_ = store.Close()
	if storeUnavailable(errors.New("the store is damaged")) {
		t.Fatal("another error must stay an error of the start")
	}
}
