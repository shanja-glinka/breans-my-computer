package safefile_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
)

// dirFixture returns an empty folder and an outside file a symlink would target.
func dirFixture(t *testing.T) (folder, victim string) {
	t.Helper()
	root := t.TempDir()
	folder = filepath.Join(root, "folder")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	victim = filepath.Join(root, "victim")
	if err := os.WriteFile(victim, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	return folder, victim
}

func TestReplaceNeverWritesThroughAPlantedTemporarySymlink(t *testing.T) {
	t.Parallel()
	folder, victim := dirFixture(t)
	if err := os.Symlink(victim, filepath.Join(folder, ".auth.json.tmp")); err != nil {
		t.Fatal(err)
	}
	d, err := safefile.Open(context.Background(), folder)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Replace(context.Background(), "auth.json", []byte("new"), 0o660); err != nil {
		t.Fatalf("replace after a planted temporary symlink: %v", err)
	}
	if raw, _ := os.ReadFile(victim); string(raw) != "outside" {
		t.Fatalf("the victim outside the folder was written: %q", raw)
	}
	if raw, _ := os.ReadFile(filepath.Join(folder, "auth.json")); string(raw) != "new" {
		t.Fatalf("content not replaced: %q", raw)
	}
}

func TestReplaceReplacesAPlantedTargetSymlinkWithoutFollowingIt(t *testing.T) {
	t.Parallel()
	folder, victim := dirFixture(t)
	if err := os.Symlink(victim, filepath.Join(folder, "auth.json")); err != nil {
		t.Fatal(err)
	}
	d, err := safefile.Open(context.Background(), folder)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Replace(context.Background(), "auth.json", []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(victim); string(raw) != "outside" {
		t.Fatalf("the symlink target was written: %q", raw)
	}
	info, err := os.Lstat(filepath.Join(folder, "auth.json"))
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the name must hold a regular file after the replace: %v %v", info, err)
	}
}

func TestReplaceSetsTheExactModeWhateverTheUmask(t *testing.T) {
	t.Parallel()
	folder, _ := dirFixture(t)
	d, err := safefile.Open(context.Background(), folder)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	for _, mode := range []os.FileMode{0o600, 0o660} {
		if err := d.Replace(context.Background(), "f", []byte("x"), mode); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(folder, "f"))
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("mode %v, want %v (%v)", info.Mode().Perm(), mode, err)
		}
	}
}

// The launcher's contract check accepts a login file only as a regular file with one link and the
// asked mode (IMPL-059 B2b-2): Replace leaves the file alone in its folder (no temporary name
// stays), with one link, even where the old file had a second name; the other name keeps the old
// content and is not written through.
func TestReplaceLeavesOneLinkAndNoTemporaryNameAndNeverWritesThroughAHardLink(t *testing.T) {
	t.Parallel()
	folder, victim := dirFixture(t)
	if err := os.WriteFile(filepath.Join(folder, "f"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(victim), "second-name")
	if err := os.Link(filepath.Join(folder, "f"), other); err != nil {
		t.Fatal(err)
	}
	d, err := safefile.Open(context.Background(), folder)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Replace(context.Background(), "f", []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(filepath.Join(folder, "f"))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("result %v %v", info, err)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Nlink != 1 {
		t.Fatalf("the file must have one link: %v", info.Sys())
	}
	if raw, _ := os.ReadFile(other); string(raw) != "old" {
		t.Fatalf("the other name was written through: %q", raw)
	}
	if raw, _ := os.ReadFile(filepath.Join(folder, "f")); string(raw) != "new" {
		t.Fatalf("content %q", raw)
	}
	names, err := d.Names(context.Background())
	if err != nil || len(names) != 1 || names[0] != "f" {
		t.Fatalf("the folder must hold only the file: %v %v", names, err)
	}
}

func TestOpenRefusesASymlinkedFolder(t *testing.T) {
	t.Parallel()
	folder, _ := dirFixture(t)
	link := filepath.Join(filepath.Dir(folder), "link")
	if err := os.Symlink(folder, link); err != nil {
		t.Fatal(err)
	}
	if _, err := safefile.Open(context.Background(), link); !errors.Is(err, safefile.ErrNotDirectory) {
		t.Fatalf("a symlinked folder must be refused: %v", err)
	}
}

func TestReadRefusesSymlinksAndOversizedFiles(t *testing.T) {
	t.Parallel()
	folder, victim := dirFixture(t)
	if err := os.Symlink(victim, filepath.Join(folder, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "big"), make([]byte, 9), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := safefile.Open(context.Background(), folder)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if _, err := d.Read(context.Background(), "linked", 100); !errors.Is(err, safefile.ErrNotRegular) {
		t.Fatalf("a symlink must not be read: %v", err)
	}
	if _, err := d.Read(context.Background(), "big", 8); !errors.Is(err, safefile.ErrNotRegular) {
		t.Fatalf("an oversized file must be refused: %v", err)
	}
}

func TestRemoveDeletesALinkWithoutTouchingItsTarget(t *testing.T) {
	t.Parallel()
	folder, victim := dirFixture(t)
	if err := os.Symlink(victim, filepath.Join(folder, "link")); err != nil {
		t.Fatal(err)
	}
	d, err := safefile.Open(context.Background(), folder)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Remove(context.Background(), "link"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(victim); string(raw) != "outside" {
		t.Fatalf("the target of the removed link changed: %q", raw)
	}
	if ok, _ := d.Exists(context.Background(), "link"); ok {
		t.Fatal("the link is still present")
	}
}

// Subdir opens a plain folder inside the handle, and refuses a planted link to one.
func TestSubdirRefusesALinkedFolder(t *testing.T) {
	t.Parallel()
	folder, _ := dirFixture(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(folder, "candidates")); err != nil {
		t.Fatal(err)
	}
	d, err := safefile.Open(context.Background(), folder)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if _, err := d.Subdir(context.Background(), "candidates"); !errors.Is(err, safefile.ErrNotDirectory) {
		t.Fatalf("a linked folder must be refused: %v", err)
	}
	if err := os.Mkdir(filepath.Join(folder, "plain"), 0o700); err != nil {
		t.Fatal(err)
	}
	child, err := d.Subdir(context.Background(), "plain")
	if err != nil {
		t.Fatalf("a plain folder must open: %v", err)
	}
	if child.Path() != filepath.Join(folder, "plain") {
		t.Fatalf("path %q", child.Path())
	}
	_ = child.Close()
}

// RemoveAll deletes a planted link without descending into its target, and removes a
// plain tree completely.
func TestRemoveAllNeverFollowsAPlantedLink(t *testing.T) {
	t.Parallel()
	folder, victim := dirFixture(t)
	outsideDir := t.TempDir()
	keep := filepath.Join(outsideDir, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(folder, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(folder, "tree", "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	d, err := safefile.Open(context.Background(), folder)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if err := d.RemoveAll(context.Background(), "linked"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(folder, "linked")); !os.IsNotExist(err) {
		t.Fatalf("the link survived: %v", err)
	}
	if raw, _ := os.ReadFile(keep); string(raw) != "keep" {
		t.Fatalf("the link target was removed: %q", raw)
	}
	if err := d.RemoveAll(context.Background(), "tree"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(folder, "tree")); !os.IsNotExist(err) {
		t.Fatalf("the tree survived: %v", err)
	}
	if err := d.RemoveAll(context.Background(), "absent"); err != nil {
		t.Fatalf("an absent entry is not an error: %v", err)
	}
	if raw, _ := os.ReadFile(victim); string(raw) != "outside" {
		t.Fatalf("the victim changed: %q", raw)
	}
}

// Mkdir creates the folder at exactly the requested mode and Names lists its entries.
func TestMkdirSetsTheExactModeAndNamesListsTheFolder(t *testing.T) {
	t.Parallel()
	folder, _ := dirFixture(t)
	d, err := safefile.Open(context.Background(), folder)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Mkdir(context.Background(), "made", 0o770); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(filepath.Join(folder, "made"))
	if err != nil || info.Mode().Perm() != 0o770 {
		t.Fatalf("mode %v (%v), want 0770", info.Mode().Perm(), err)
	}
	names, err := d.Names(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "made" {
		t.Fatalf("names %v, want the new folder alone", names)
	}
}

// readWithin runs Read and fails the test when it does not return in time: a blocked
// open of a FIFO is the hang that the read must never have.
func readWithin(t *testing.T, d *safefile.Dir, name string) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := d.Read(context.Background(), name, 100)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("Read of %s blocked", name)
		return nil
	}
}

// A FIFO where a regular file was expected is refused at once, not waited on.
func TestReadRefusesAFIFOWithoutBlocking(t *testing.T) {
	t.Parallel()
	folder, _ := dirFixture(t)
	if err := syscall.Mkfifo(filepath.Join(folder, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := safefile.Open(context.Background(), folder)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if err := readWithin(t, d, "pipe"); !errors.Is(err, safefile.ErrNotRegular) {
		t.Fatalf("a FIFO must be refused as not regular: %v", err)
	}
}

// A regular file swapped for a FIFO between the check and the open opens without
// blocking and is refused on the type of the opened object.
func TestReadRefusesAFIFOSwappedInAfterTheCheck(t *testing.T) {
	t.Parallel()
	folder, _ := dirFixture(t)
	path := filepath.Join(folder, "auth.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := safefile.Open(context.Background(), folder)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	d.SetAfterCheck(func(string) {
		if err := os.Remove(path); err != nil {
			t.Error(err)
		}
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Error(err)
		}
	})
	if err := readWithin(t, d, "auth.json"); !errors.Is(err, safefile.ErrNotRegular) {
		t.Fatalf("a FIFO swapped in after the check must be refused as not regular: %v", err)
	}
}

// A file swapped for another regular file after the check is refused as changed, and a
// link swapped in is not followed.
func TestReadRefusesAnEntrySwappedInAfterTheCheck(t *testing.T) {
	t.Parallel()
	folder, victim := dirFixture(t)
	path := filepath.Join(folder, "auth.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := safefile.Open(context.Background(), folder)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	d.SetAfterCheck(func(string) {
		_ = os.Remove(path)
		_ = os.WriteFile(path, []byte("{\"other\":1}"), 0o600)
	})
	if err := readWithin(t, d, "auth.json"); !errors.Is(err, safefile.ErrChanged) {
		t.Fatalf("a replaced regular file must be refused as changed: %v", err)
	}
	d.SetAfterCheck(func(string) {
		_ = os.Remove(path)
		_ = os.Symlink(victim, path)
	})
	if err := readWithin(t, d, "auth.json"); err == nil {
		t.Fatal("a link swapped in after the check must not be read")
	}
}

// The setgid bit of a requested mode is kept on the new folder, so the group of a
// setgid parent flows into the candidate folders made inside it.
func TestMkdirKeepsSetgidAndSticky(t *testing.T) {
	t.Parallel()
	folder, _ := dirFixture(t)
	d, err := safefile.Open(context.Background(), folder)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Mkdir(context.Background(), "candidate", 0o770|fs.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	if err := d.Mkdir(context.Background(), "shared", 0o770|fs.ModeSetgid|fs.ModeSticky); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]fs.FileMode{"candidate": fs.ModeSetgid, "shared": fs.ModeSetgid | fs.ModeSticky} {
		info, err := os.Lstat(filepath.Join(folder, name))
		if err != nil || info.Mode()&(fs.ModeSetgid|fs.ModeSticky) != want || info.Mode().Perm() != 0o770 {
			t.Fatalf("%s mode %v (%v), want %v with 0770", name, info.Mode(), err, want)
		}
	}
}
