package appledev

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDeveloperGitStaysInsideTools(t *testing.T) {
	dir := t.TempDir()
	at := filepath.Join(dir, "usr", "bin", "git")
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if !hasGit(dir) {
		t.Fatal("developer tool was not found")
	}
	alias := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "usr"), filepath.Join(alias, "usr")); err != nil {
		t.Fatal(err)
	}
	if hasGit(alias) {
		t.Fatal("a link outside the tool folder was followed")
	}
}
