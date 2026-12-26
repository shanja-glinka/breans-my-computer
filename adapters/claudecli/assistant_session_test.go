package claudecli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestAssistantSessionArgsLoadNoOwnerSettingsAndDisableHooks: the live session's argv keeps the owner's settings out and loads a
// private profile that disables every hook; the release removes it.
func TestAssistantSessionArgsLoadNoOwnerSettingsAndDisableHooks(t *testing.T) {
	root := filepath.Join(t.TempDir(), "claude")
	args, release, err := AssistantSessionArgs(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 4 || !slices.Equal(args[:3], []string{"--setting-sources", "", "--settings"}) || filepath.Dir(args[3]) != root {
		t.Fatalf("args %q", args)
	}
	path := args[3]
	// A second backend gets its own file: releasing one leaves the other (review F1B-08).
	other, releaseOther, err := AssistantSessionArgs(context.Background(), root)
	if err != nil || other[3] == path {
		t.Fatalf("second profile %q %v", other, err)
	}
	if err := releaseOther(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != `{"autoMemoryEnabled":false,"disableAllHooks":true,"permissions":{"deny":["Read"]}}` {
		t.Fatalf("profile %q %v", raw, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("profile mode %v %v", info, err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("profile left: %v", err)
	}
	if _, _, err := AssistantSessionArgs(context.Background(), "relative"); err == nil {
		t.Fatalf("a relative root was accepted")
	}
}
