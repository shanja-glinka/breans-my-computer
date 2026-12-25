package worksession

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// IMPL-059 B7: at startup the runtime removes the token payloads of keys without a live pane
// (a start that died between the launch and the pane), including a half-written one, and keeps
// the payload of a key whose pane is alive. Files that are not payloads are left alone.
func TestSweepToolTokensRemovesOnlyThePayloadsOfKeysWithoutALivePane(t *testing.T) {
	briefs := mcpTokenTestRoot(t)
	token := strings.Repeat("3", 64)
	const liveKey = "fedcba9876543210fedcba9876543210"
	for _, key := range []string{mcpTokenTestKey, liveKey} {
		if _, err := writeToolToken(briefs, key, token); err != nil {
			t.Fatal(err)
		}
	}
	half := filepath.Join(briefs, mcpTokenTestKey+toolTokenSuffix+".new-0123")
	other := filepath.Join(briefs, mcpTokenTestKey+".pending")
	for _, f := range []string{half, other} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tmux := &Tmux{briefs: briefs}
	n, err := tmux.SweepToolTokens(map[string]bool{liveKey: true})
	if err != nil || n != 2 {
		t.Fatalf("swept %d, %v; want the payload and the half-written one", n, err)
	}
	for path, wantGone := range map[string]bool{
		filepath.Join(briefs, mcpTokenTestKey+toolTokenSuffix): true,
		half: true,
		filepath.Join(briefs, liveKey+toolTokenSuffix): false,
		other: false,
	} {
		_, err := os.Lstat(path)
		if gone := errors.Is(err, os.ErrNotExist); gone != wantGone {
			t.Errorf("%s: gone=%v, want %v", filepath.Base(path), gone, wantGone)
		}
	}
	// A directory that is not the private briefs directory is refused, not swept.
	if err := os.Chmod(briefs, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := tmux.SweepToolTokens(nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unsafe briefs directory was swept: %v", err)
	}
}

// A removal that fails is reported to the caller with its count, and the other files still go.
func TestSweepToolTokensReportsRemovalsThatFailAndContinues(t *testing.T) {
	briefs := mcpTokenTestRoot(t)
	const stuckKey = "fedcba9876543210fedcba9876543210"
	// A directory under a payload's name cannot be removed as a file.
	if err := os.MkdirAll(filepath.Join(briefs, stuckKey+toolTokenSuffix, "keep"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := writeToolToken(briefs, mcpTokenTestKey, strings.Repeat("3", 64)); err != nil {
		t.Fatal(err)
	}
	n, err := (&Tmux{briefs: briefs}).SweepToolTokens(nil)
	if n != 1 || err == nil || !strings.Contains(err.Error(), "1 token files of the sweep failed") {
		t.Fatalf("swept %d, %v; want the removable payload gone and one reported failure", n, err)
	}
}
