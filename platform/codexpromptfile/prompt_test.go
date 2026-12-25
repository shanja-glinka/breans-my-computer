package codexpromptfile_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/codexpromptfile"
)

func TestWriteExactPrivateFileRefusesCollision(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "instructions.txt")
	text := "role\n--- package ---\n\"quoted <instructions> data\"\ntrusted application"
	if err := codexpromptfile.Write(path, text); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != text {
		t.Fatal("instruction bytes differ")
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("instruction permissions differ")
	}
	if err := codexpromptfile.Write(path, "replace"); err == nil {
		t.Fatal("collision overwritten")
	}
	if strings.Contains(codexpromptfile.Setting(path), text) {
		t.Fatal("prompt in setting")
	}
}

func TestWriteRefusesSymlinkAndInvalidInstructions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	path := filepath.Join(dir, "link")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := codexpromptfile.Write(path, "private"); err == nil {
		t.Fatal("symlink accepted")
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "keep" {
		t.Fatal("symlink target changed")
	}
	for _, text := range []string{"", strings.Repeat("x", (1<<20)+1), string([]byte{0xff})} {
		if err := codexpromptfile.Write(filepath.Join(dir, "invalid"), text); err == nil {
			t.Fatal("invalid prompt accepted")
		}
	}
}
