//go:build darwin || linux

package hostfiles

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type session struct {
	dir  string
	root *Root
}

func newSession(t *testing.T) session {
	t.Helper()
	dir := tempRoot(t)
	return session{dir: dir, root: openRoot(t, dir)}
}

func materialize(t *testing.T, s *Store, ss session, b *TurnBudget, id, name string, evict bool) (Copy, error) {
	t.Helper()
	return s.Materialize(context.Background(), ss.root, b, id, name, evict)
}

func TestMaterializeWritesAnIndependentReadOnlyCopy(t *testing.T) {
	s, storeDir := newStore(t)
	ss := newSession(t)
	id := testID(20)
	put(t, s, id, "canonical bytes")
	c, err := materialize(t, s, ss, NewTurnBudget(1<<20), id, "Мой отчёт.txt", false)
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != id+"-Мой_отчёт.txt" || c.RelPath != "attachments/"+c.Name || c.Size != 15 {
		t.Fatalf("%+v", c)
	}
	copyPath := filepath.Join(ss.dir, "attachments", c.Name)
	canonical := filepath.Join(storeDir, id)
	if got := read(t, copyPath); got != "canonical bytes" {
		t.Fatalf("copy holds %q", got)
	}
	copyIno, copyLinks := ino(t, copyPath)
	canonIno, canonLinks := ino(t, canonical)
	if copyIno == canonIno || copyLinks != 1 || canonLinks != 1 {
		t.Fatalf("the copy is linked to the canonical file: inodes %d/%d links %d/%d", copyIno, canonIno, copyLinks, canonLinks)
	}
	if info, _ := os.Stat(copyPath); info.Mode().Perm() != 0o400 {
		t.Fatalf("mode %v", info.Mode())
	}
	// The agent tampers with its copy.
	if err := os.Chmod(copyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	write(t, copyPath, "TAMPERED")
	if got := read(t, canonical); got != "canonical bytes" {
		t.Fatalf("canonical bytes changed: %q", got)
	}
	if err := os.Remove(copyPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(canonical); err != nil {
		t.Fatal("canonical file lost")
	}
	// A new turn re-creates the copy over a tampered one.
	write(t, copyPath, "TAMPERED AGAIN")
	if _, err := materialize(t, s, ss, NewTurnBudget(1<<20), id, "Мой отчёт.txt", false); err != nil {
		t.Fatal(err)
	}
	if got := read(t, copyPath); got != "canonical bytes" {
		t.Fatalf("copy not renewed: %q", got)
	}
}

func TestMaterializeRefusesAnAttachmentsSymlinkWithoutFollowingOrRepairingIt(t *testing.T) {
	s, _ := newStore(t)
	ss := newSession(t)
	outside := tempRoot(t)
	put(t, s, testID(21), "x")
	link := filepath.Join(ss.dir, "attachments")
	mustSymlink(t, outside, link)
	if _, err := materialize(t, s, ss, NewTurnBudget(100), testID(21), "a.txt", false); !errors.Is(err, ErrUnsafeDestination) {
		t.Fatalf("got %v", err)
	}
	if n := names(t, outside); len(n) != 0 {
		t.Fatalf("something was created outside the session: %v", n)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the symlink was removed or replaced")
	}
}

func TestMaterializeRefusesAnAttachmentsFile(t *testing.T) {
	s, _ := newStore(t)
	ss := newSession(t)
	put(t, s, testID(22), "x")
	write(t, filepath.Join(ss.dir, "attachments"), "a file, not a directory")
	if _, err := materialize(t, s, ss, NewTurnBudget(100), testID(22), "a.txt", false); !errors.Is(err, ErrUnsafeDestination) {
		t.Fatalf("got %v", err)
	}
	if got := read(t, filepath.Join(ss.dir, "attachments")); got != "a file, not a directory" {
		t.Fatalf("the file was changed: %q", got)
	}
}

// The agent swaps attachments for a symlink to an outside directory at each step of the operation. Every step already
// holds a descriptor, so nothing lands outside the session; and the host does not report a copy it cannot vouch for.
func TestMaterializeSwapDuringTheOperationCannotLeaveTheSession(t *testing.T) {
	for _, step := range []string{"attachments", "temp", "written", "published"} {
		t.Run(step, func(t *testing.T) {
			s, _ := newStore(t)
			ss := newSession(t)
			outside := tempRoot(t)
			write(t, filepath.Join(outside, "keep.txt"), "KEEP")
			put(t, s, testID(23), "payload")
			swapped := false
			ss.root.hook = func(got string) {
				if got != step || swapped {
					return
				}
				swapped = true
				if err := os.Rename(filepath.Join(ss.dir, "attachments"), filepath.Join(ss.dir, "moved")); err != nil {
					t.Error(err)
					return
				}
				mustSymlink(t, outside, filepath.Join(ss.dir, "attachments"))
			}
			b := NewTurnBudget(100)
			c, err := materialize(t, s, ss, b, testID(23), "a.txt", false)
			if !swapped {
				t.Fatal("the hook never ran")
			}
			if !errors.Is(err, ErrMaterializationTampered) || c.RelPath != "" || b.Used() != 0 {
				t.Fatalf("got %+v %v (budget %d)", c, err, b.Used())
			}
			if n := names(t, outside); len(n) != 1 || n[0] != "keep.txt" || read(t, filepath.Join(outside, "keep.txt")) != "KEEP" {
				t.Fatalf("the outside directory changed: %v", n)
			}
		})
	}
}

func TestMaterializeReplacesAPlantedSymlinkAtTheCopyNameWithoutTouchingItsTarget(t *testing.T) {
	s, _ := newStore(t)
	ss := newSession(t)
	outside := tempRoot(t)
	write(t, filepath.Join(outside, "victim.txt"), "VICTIM")
	put(t, s, testID(24), "payload")
	if err := os.MkdirAll(filepath.Join(ss.dir, "attachments"), 0o700); err != nil {
		t.Fatal(err)
	}
	name := testID(24) + "-a.txt"
	mustSymlink(t, filepath.Join(outside, "victim.txt"), filepath.Join(ss.dir, "attachments", name))
	if _, err := materialize(t, s, ss, NewTurnBudget(100), testID(24), "a.txt", false); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(outside, "victim.txt")); got != "VICTIM" {
		t.Fatalf("the target was written through the link: %q", got)
	}
	if got := read(t, filepath.Join(ss.dir, "attachments", name)); got != "payload" {
		t.Fatalf("copy %q", got)
	}
}

func TestMaterializeRefusesADirectoryAtTheCopyNameAndLeavesNoTemp(t *testing.T) {
	s, _ := newStore(t)
	ss := newSession(t)
	put(t, s, testID(25), "payload")
	name := testID(25) + "-a.txt"
	if err := os.MkdirAll(filepath.Join(ss.dir, "attachments", name, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := materialize(t, s, ss, NewTurnBudget(100), testID(25), "a.txt", false); !errors.Is(err, ErrUnsafeDestination) {
		t.Fatalf("got %v", err)
	}
	if n := names(t, filepath.Join(ss.dir, "attachments")); len(n) != 1 || n[0] != name {
		t.Fatalf("attachments holds %v", n)
	}
}

func TestMaterializeBudget(t *testing.T) {
	s, _ := newStore(t)
	ss := newSession(t)
	for i, size := range []int{40, 40, 40, 200} {
		put(t, s, testID(30+i), strings.Repeat("a", size))
	}
	b := NewTurnBudget(100)
	// A file larger than the whole budget is refused with a reason.
	if _, err := materialize(t, s, ss, b, testID(33), "big.bin", true); !errors.Is(err, ErrBudget) {
		t.Fatalf("got %v", err)
	}
	if _, err := materialize(t, s, ss, b, testID(30), "one.txt", false); err != nil {
		t.Fatal(err)
	}
	if _, err := materialize(t, s, ss, b, testID(31), "two.txt", false); err != nil {
		t.Fatal(err)
	}
	// At the start of a turn nothing is evicted: the rest stays "available by id".
	if _, err := materialize(t, s, ss, b, testID(32), "three.txt", false); !errors.Is(err, ErrBudget) {
		t.Fatalf("got %v", err)
	}
	if b.Used() != 80 {
		t.Fatalf("used %d", b.Used())
	}
	// Opening the first again makes the second the least recently opened.
	if _, err := materialize(t, s, ss, b, testID(30), "one.txt", true); err != nil {
		t.Fatal(err)
	}
	if b.Used() != 80 {
		t.Fatalf("a re-opened copy was counted twice: %d", b.Used())
	}
	if _, err := materialize(t, s, ss, b, testID(32), "three.txt", true); err != nil {
		t.Fatal(err)
	}
	have := names(t, filepath.Join(ss.dir, "attachments"))
	if len(have) != 2 || have[0] != testID(30)+"-one.txt" || have[1] != testID(32)+"-three.txt" {
		t.Fatalf("attachments holds %v", have)
	}
	if b.Used() != 80 {
		t.Fatalf("used %d", b.Used())
	}
	if err := s.Release(ss.root, b); err != nil {
		t.Fatal(err)
	}
	if n := names(t, filepath.Join(ss.dir, "attachments")); len(n) != 0 || b.Used() != 0 {
		t.Fatalf("release left %v (%d bytes)", n, b.Used())
	}
}

func TestEvictNeverFollowsASymlinkAndStaysInTheSession(t *testing.T) {
	s, _ := newStore(t)
	ss := newSession(t)
	outside := tempRoot(t)
	write(t, filepath.Join(outside, "victim.txt"), "VICTIM")
	put(t, s, testID(40), "payload")
	b := NewTurnBudget(100)
	c, err := materialize(t, s, ss, b, testID(40), "a.txt", false)
	if err != nil {
		t.Fatal(err)
	}
	// The agent puts a symlink to an outside file where the copy was.
	copyPath := filepath.Join(ss.dir, c.RelPath)
	if err := os.Chmod(filepath.Dir(copyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(copyPath); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, filepath.Join(outside, "victim.txt"), copyPath)
	if freed, err := s.Evict(ss.root, b, 1); err != nil || freed != 7 {
		t.Fatalf("freed %d, %v", freed, err)
	}
	if got := read(t, filepath.Join(outside, "victim.txt")); got != "VICTIM" {
		t.Fatalf("the target was removed or changed: %q", got)
	}
	if _, err := os.Lstat(copyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the planted link was not unlinked")
	}
}

func TestEvictRefusesAnAttachmentsSymlinkAndSwapDuringEvict(t *testing.T) {
	s, _ := newStore(t)
	ss := newSession(t)
	outside := tempRoot(t)
	put(t, s, testID(41), "payload")
	b := NewTurnBudget(100)
	c, err := materialize(t, s, ss, b, testID(41), "a.txt", false)
	if err != nil {
		t.Fatal(err)
	}
	// An outside directory holding a file of the same name must survive an eviction that follows the swapped entry.
	write(t, filepath.Join(outside, c.Name), "OUTSIDE COPY")
	if err := os.Rename(filepath.Join(ss.dir, "attachments"), filepath.Join(ss.dir, "moved")); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, outside, filepath.Join(ss.dir, "attachments"))
	if _, err := s.Evict(ss.root, b, 1); !errors.Is(err, ErrUnsafeDestination) {
		t.Fatalf("got %v", err)
	}
	if got := read(t, filepath.Join(outside, c.Name)); got != "OUTSIDE COPY" {
		t.Fatal("an outside file was removed")
	}
	// Swap during: the symlink appears after the directory was opened.
	if err := os.Remove(filepath.Join(ss.dir, "attachments")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(ss.dir, "moved"), filepath.Join(ss.dir, "attachments")); err != nil {
		t.Fatal(err)
	}
	ss.root.hook = func(step string) {
		if step != "attachments" {
			return
		}
		_ = os.Rename(filepath.Join(ss.dir, "attachments"), filepath.Join(ss.dir, "moved"))
		mustSymlink(t, outside, filepath.Join(ss.dir, "attachments"))
	}
	if _, err := s.Evict(ss.root, b, 1); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(outside, c.Name)); got != "OUTSIDE COPY" {
		t.Fatal("an outside file was removed during the swap")
	}
	if n := names(t, filepath.Join(ss.dir, "moved")); len(n) != 0 {
		t.Fatalf("the pinned directory still holds %v", n)
	}
}

func TestMaterializeOfAMissingFileAndBadID(t *testing.T) {
	s, _ := newStore(t)
	ss := newSession(t)
	if _, err := materialize(t, s, ss, NewTurnBudget(100), testID(50), "a", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if _, err := materialize(t, s, ss, NewTurnBudget(100), "../x", "a", false); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("got %v", err)
	}
	// Nothing was created in the session by a failed materialization.
	if n := names(t, ss.dir); len(n) != 0 {
		t.Fatalf("session holds %v", n)
	}
}
