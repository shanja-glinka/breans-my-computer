package codexcatalogfile_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/codexcatalogfile"
)

func TestBundledCatalogPreservesCompletePublicIdentityAndConcurrentPayload(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	first, err := codexcatalogfile.Prepare("", home, models.TestLuna)
	if err != nil {
		t.Fatal(err)
	}
	second, err := codexcatalogfile.Prepare("", home, models.TestLuna)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(first.File)
	digest := sha256.Sum256(data)
	if err != nil || len(data) != 423188 || hex.EncodeToString(digest[:]) != "a70fb24ef5853aec885c5db329b9b80d4dc8a6cd70dad74490cb184f2067705f" {
		t.Fatal("complete public catalog identity differs")
	}
	var body struct {
		Models []struct {
			Slug string `json:"slug"`
			Lite bool   `json:"use_responses_lite"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &body); err != nil || len(body.Models) != 10 {
		t.Fatal("model catalog projected")
	}
	luna := 0
	for _, model := range body.Models {
		if model.Slug == models.TestLuna {
			luna++
			if model.Lite {
				t.Fatal("Luna still selects Lite")
			}
		}
	}
	if luna != 1 {
		t.Fatal("Luna selection ambiguous")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(second.File); err != nil || string(b) != string(data) {
		t.Fatal("one cleanup altered another active payload")
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLaunchCleanupUsesHeldDirectoryAndPreservesOutsideReplacement(t *testing.T) {
	t.Parallel()
	home, outside := t.TempDir(), t.TempDir()
	marker := filepath.Join(outside, "keep")
	if err := os.WriteFile(marker, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := codexcatalogfile.Prepare("", home, models.TestLuna)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(l.Directory, "outside-link")); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(home, "moved")
	if err := os.Rename(l.Directory, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, l.Directory); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err == nil {
		t.Fatal("parent replacement silently accepted")
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "outside" {
		t.Fatal("cleanup traversed outside replacement")
	}
	if info, err := os.Lstat(l.Directory); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("foreign parent replacement removed")
	}
	if entries, err := os.ReadDir(moved); err != nil || len(entries) != 0 {
		t.Fatal("held owned tree was not cleared")
	}
}

func TestBundledCatalogRefusesUnknownModelWithoutPayload(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if _, err := codexcatalogfile.Prepare("", home, "other"); err == nil {
		t.Fatal("bundle silently selected another model")
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatal("refusal left payload")
	}
}

func TestPrepareAcceptsSetgidSessionLayoutAndRefusesGroupWritableHome(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), "session")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	setgidDir(t, home)
	l, err := codexcatalogfile.Prepare("", home, models.TestLuna)
	if err != nil {
		t.Fatalf("setgid session layout refused: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	group := filepath.Join(t.TempDir(), "group")
	if err := os.Mkdir(group, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(group, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, err := codexcatalogfile.Prepare("", group, models.TestLuna); err == nil {
		t.Fatal("group-writable home accepted")
	}
}

// setgidDir gives dir the setgid bit through its effective group, which its owner
// may set; the test is skipped where the bit does not stick.
func setgidDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chown(dir, -1, os.Getegid()); err != nil {
		t.Skipf("effective group not settable: %v", err)
	}
	if err := os.Chmod(dir, os.ModeSetgid|0o700); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode()&os.ModeSetgid == 0 {
		t.Skip("setgid bit not set on this host")
	}
}
