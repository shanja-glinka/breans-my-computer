package claudecli

import (
	"os"
	"path/filepath"
	"testing"
)

// TestHandsProbeMarker requires one exact write in the probe's own directory.
func TestHandsProbeMarker(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "allowed")
	if probeRanOnce(dir) {
		t.Fatal("accepted a missing marker")
	}
	for _, value := range []string{"once", "onceonce", "once\n", ""} {
		if err := os.WriteFile(marker, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		if probeRanOnce(dir) != (value == "once") {
			t.Fatalf("wrong result for marker %q", value)
		}
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "copy"), []byte("once"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("copy", marker); err != nil {
		t.Fatal(err)
	}
	if probeRanOnce(dir) {
		t.Fatal("accepted a link to the marker")
	}
}
