package hostworker

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestWritePrivateNeverWritesThroughALink (IMPL-059 B8d2c): a link planted at the old predictable temporary name is never
// opened, and a link at the final path is refused. In both cases the link's target keeps its bytes, and the write of the
// planted-temporary case lands at the final path as a regular 0600 file.
func TestWritePrivateNeverWritesThroughALink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere.txt")
	if err := os.WriteFile(target, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func(path string) string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	path := filepath.Join(dir, "state.json")
	if err := os.Symlink(target, path+".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := writePrivate(path, []byte(`{"ok":true}`)); err != nil {
		t.Fatalf("writePrivate with a planted temporary link: %v", err)
	}
	if got := read(target); got != "untouched" {
		t.Fatalf("the planted temporary link was written through: target = %q", got)
	}
	if got := read(path); got != `{"ok":true}` {
		t.Fatalf("final file = %q", got)
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("final file is not a regular 0600 file: %v %v", info, err)
	}

	final := filepath.Join(dir, "final.json")
	if err := os.Symlink(target, final); err != nil {
		t.Fatal(err)
	}
	if err := writePrivate(final, []byte("replaced")); err == nil {
		t.Fatal("a link at the final path was accepted")
	}
	if got := read(target); got != "untouched" {
		t.Fatalf("a link at the final path was written through: target = %q", got)
	}
	if info, err := os.Lstat(final); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the refused final link was replaced: %v %v", info, err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(leftovers) != 1 || leftovers[0] != path+".tmp" {
		t.Fatalf("temporary files left behind = %v, want only the planted link", leftovers)
	}
}

// TestWritePrivateGroupSetsTheGroupOnTheDescriptor (IMPL-059 B8d2c): with a group the file gets it with mode 0640, on the
// open descriptor; the group is the caller's own, so the test runs without root.
func TestWritePrivateGroupSetsTheGroupOnTheDescriptor(t *testing.T) {
	gid := os.Getgid()
	if gid <= 0 {
		t.Skip("needs a group id above zero")
	}
	path := filepath.Join(t.TempDir(), "worker.json")
	if err := writePrivateGroup(path, []byte(`{}`), gid); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %v, want 0640", info.Mode().Perm())
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Gid) != gid {
		t.Fatalf("group of the file = %v, want %d", info.Sys(), gid)
	}
}
