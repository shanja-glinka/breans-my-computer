//go:build darwin || linux

package hostfiles

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// HF-1.

// The written file must still be open when the publication is verified. With the descriptor held its inode cannot be handed
// to a file the agent plants after deleting ours, so the planted file never matches.
func TestMaterializeVerifiesAgainstTheLiveDescriptorOfTheWrittenFile(t *testing.T) {
	s, _ := newStore(t)
	ss := newSession(t)
	id := testID(200)
	put(t, s, id, "payload")
	called := false
	s.beforeVerify = func(f *os.File) {
		called = true
		var live unix.Stat_t
		if err := unix.Fstat(int(f.Fd()), &live); err != nil {
			t.Errorf("the written file is not open at verification: %v", err)
			return
		}
		// The agent deletes the published copy and plants another regular file of the same size, one link.
		copyPath := filepath.Join(ss.dir, "attachments", id+"-a.txt")
		if err := os.Remove(copyPath); err != nil {
			t.Error(err)
			return
		}
		if err := os.WriteFile(copyPath, []byte("PLANTED"), 0o600); err != nil {
			t.Error(err)
			return
		}
		var planted syscall.Stat_t
		if err := syscall.Lstat(copyPath, &planted); err != nil {
			t.Error(err)
			return
		}
		if uint64(planted.Ino) == live.Ino {
			t.Error("the planted file got the inode of the file the host holds open")
		}
	}
	b := NewTurnBudget(100)
	c, err := materialize(t, s, ss, b, id, "a.txt", false)
	if !called {
		t.Fatal("the verification hook never ran")
	}
	if !errors.Is(err, ErrMaterializationTampered) || c.RelPath != "" || b.Used() != 0 {
		t.Fatalf("got %+v %v (budget %d)", c, err, b.Used())
	}
}

// HF-6.

// TestAParentThatCannotBeSyncedIsNotDeclaredDurable: a parent the host may not open for the sync (EACCES, EPERM) fails the
// open and leaves no marker, at any depth; a missing permission is not a proof of durability.
func TestAParentThatCannotBeSyncedIsNotDeclaredDurable(t *testing.T) {
	for _, denied := range []error{unix.EACCES, unix.EPERM} {
		base := tempRoot(t)
		dir := filepath.Join(base, "x", "store")
		for _, at := range []string{filepath.Join(base, "x"), base, filepath.Dir(base)} {
			hook := openHooks{syncPath: func(p string) error {
				if p == at {
					return denied
				}
				return nil
			}}
			s, err := openStore(Config{Dir: dir}, hook)
			if err == nil {
				_ = s.Close()
				t.Fatalf("%v at %s: the store was opened as durable", denied, at)
			}
			if _, err := os.Lstat(filepath.Join(dir, syncedName)); err == nil {
				t.Fatalf("%v at %s: the durability marker was written", denied, at)
			}
		}
		s, err := openStore(Config{Dir: dir}, openHooks{syncPath: func(string) error { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
	}
}

func TestReopenRestoresTheDurabilityOfParentsAfterAFailedSync(t *testing.T) {
	base := tempRoot(t)
	dir := filepath.Join(base, "x", "store")
	fail := true
	var calls []string
	hook := openHooks{syncPath: func(p string) error {
		calls = append(calls, p)
		if fail && p == base {
			return unix.EIO
		}
		return nil
	}}
	if _, err := openStore(Config{Dir: dir}, hook); err == nil {
		t.Fatal("a failed parent sync was reported as success")
	}
	if _, err := os.Lstat(filepath.Join(dir, syncedName)); err == nil {
		t.Fatal("the durability marker was written although a sync failed")
	}
	fail, calls = false, nil
	s, err := openStore(Config{Dir: dir}, hook)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, p := range calls {
		got[p] = true
	}
	for _, want := range []string{base, filepath.Join(base, "x"), dir} {
		if !got[want] {
			t.Errorf("the reopen did not sync %s (synced %v)", want, calls)
		}
	}
	_ = s.Close()
	// Once everything is durable the marker spares the syncs.
	calls = nil
	s, err = openStore(Config{Dir: dir}, hook)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // test
	if len(calls) != 0 {
		t.Fatalf("a durable store was synced again: %v", calls)
	}
}

// HF-8.

// gate holds every reader at its first Read until all of them have started, so that all Puts stage before any publishes.
type gate struct {
	r       *strings.Reader
	started *sync.WaitGroup
	once    sync.Once
}

func (g *gate) Read(p []byte) (int, error) {
	g.once.Do(func() { g.started.Done(); g.started.Wait() })
	return g.r.Read(p)
}

func TestConcurrentReuseInAFullStoreIsNeverRefused(t *testing.T) {
	s, _ := newStore(t, func(c *Config) { c.MaxTotalBytes = 4 })
	id := testID(210)
	const n = 6
	var started, done sync.WaitGroup
	started.Add(n)
	results := make([]PutResult, n)
	errs := make([]error, n)
	for i := range n {
		done.Go(func() {
			results[i], errs[i] = s.Put(context.Background(), id, &gate{r: strings.NewReader("data"), started: &started}, 10)
		})
	}
	done.Wait()
	fresh := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("put %d: %v", i, errs[i])
		}
		if !results[i].Reused {
			fresh++
		}
	}
	if fresh != 1 || s.Used() != 4 || s.pending != 0 {
		t.Fatalf("fresh %d used %d pending %d", fresh, s.Used(), s.pending)
	}
}

// HF-13.

type names3 struct {
	mu   sync.Mutex
	list []string
}

func (n *names3) next() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.list[0]
	if len(n.list) > 1 {
		n.list = n.list[1:]
	}
	return v
}

func TestAnExistingTempFileIsNotRemovedOnANameCollision(t *testing.T) {
	s, dir := newStore(t)
	other := filepath.Join(dir, ".tmp-collide")
	write(t, other, "SOMEONE ELSE'S TEMP")
	gen := &names3{list: []string{".tmp-collide", ".tmp-fresh"}}
	s.tempNameFn = gen.next
	id := testID(220)
	if _, err := s.Put(context.Background(), id, strings.NewReader("mine"), 100); err != nil {
		t.Fatal(err)
	}
	if got := read(t, other); got != "SOMEONE ELSE'S TEMP" {
		t.Fatalf("the colliding file was removed or changed: %q", got)
	}
	if got := read(t, filepath.Join(dir, id)); got != "mine" {
		t.Fatalf("stored %q", got)
	}
}

func TestACollisionWithAnActiveTempDoesNotUnregisterIt(t *testing.T) {
	s, dir := newStore(t)
	gen := &names3{list: []string{".tmp-a", ".tmp-a", ".tmp-b"}}
	s.tempNameFn = gen.next
	r := &stallReader{first: []byte("first"), stalled: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := s.Put(context.Background(), testID(221), r, 100)
		done <- err
	}()
	<-r.stalled
	// The second Put draws the name the first one holds.
	if _, err := s.Put(context.Background(), testID(222), strings.NewReader("second"), 100); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	_, active := s.active[".tmp-a"]
	s.mu.Unlock()
	if !active {
		t.Fatal("the live Put lost its registration")
	}
	if _, err := os.Lstat(filepath.Join(dir, ".tmp-a")); err != nil {
		t.Fatal("the live Put's temporary file was removed")
	}
	close(r.release)
	if err := <-done; err != nil {
		t.Fatalf("the first Put failed: %v", err)
	}
	if got := read(t, filepath.Join(dir, testID(221))); got != "first" {
		t.Fatalf("stored %q", got)
	}
}

// HF-14.

func TestClassifyKeepsTechnicalFailuresApartFromAWrongFileType(t *testing.T) {
	dir := tempRoot(t)
	write(t, filepath.Join(dir, "reg"), "x")
	mustSymlink(t, dir, filepath.Join(dir, "link"))
	fd, err := openat(unix.AT_FDCWD, dir, dirFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd) //nolint:errcheck // test
	for _, errno := range []unix.Errno{unix.EMFILE, unix.ENFILE, unix.EIO, unix.EACCES} {
		cerr := classify(fd, "reg", "reg", errno)
		var e *Error
		if !errors.Is(cerr, ErrIOError) || errors.Is(cerr, ErrNotRegularFile) || !errors.As(cerr, &e) {
			t.Errorf("%v: got %v, want io_error", errno, cerr)
			continue
		}
		if strings.Contains(cerr.Error(), errno.Error()) || !strings.Contains(e.Internal, errno.Error()) {
			t.Errorf("%v: the cause must be in Internal only: %q / %q", errno, cerr.Error(), e.Internal)
		}
	}
	for _, c := range []struct {
		name  string
		errno unix.Errno
		want  error
	}{
		{"reg", unix.ENOTDIR, ErrNotRegularFile},
		{"reg", unix.EISDIR, ErrNotRegularFile},
		{"reg", unix.ENXIO, ErrNotRegularFile},
		{"link", unix.ENOTDIR, ErrSymlinkInPath},
		{"link", unix.ELOOP, ErrSymlinkInPath},
		{"none", unix.ENOENT, ErrNotFound},
	} {
		if cerr := classify(fd, c.name, c.name, c.errno); !errors.Is(cerr, c.want) {
			t.Errorf("%s/%v: got %v, want %v", c.name, c.errno, cerr, c.want)
		}
	}
}
