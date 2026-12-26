package pagefiles

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

// TestPageFileNestedPolicy verifies each directory before releasing the previous handle.
func TestPageFileNestedPolicy(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "site", "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "site", "assets", "style.css"), []byte("body{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("assets", filepath.Join(dir, "site", "link")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	const name = "site/assets/style.css"
	for _, blocked := range []string{"site", "assets", "style.css"} {
		if f, _, err := pageFile(root, name, func(part string) bool { return part != blocked }); err == nil {
			_ = f.Close()
			t.Fatalf("opened file through denied component %q", blocked)
		}
	}
	allowed := func(string) bool { return true }
	if f, _, err := pageFile(root, "site/link/style.css", allowed); err == nil {
		_ = f.Close()
		t.Fatal("followed directory link")
	}
	f, _, err := pageFile(root, name, allowed)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if data, err := io.ReadAll(f); err != nil || string(data) != "body{}" {
		t.Fatalf("reading nested asset: %q, %v", data, err)
	}
	if _, err := root.Stat("site"); err != nil {
		t.Fatalf("caller's root closed: %v", err)
	}
}
