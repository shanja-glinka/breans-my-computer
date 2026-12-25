//go:build darwin || linux

package hostfiles

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// findTemp returns the path of the one temporary file under dir.
func findTemp(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), tempPrefix) {
			return filepath.Join(dir, e.Name())
		}
	}
	t.Fatalf("no temporary file under %s", dir)
	return ""
}

func diskBytes(t *testing.T, dir string) int64 {
	t.Helper()
	var total int64
	for _, n := range names(t, dir) {
		if !ValidID(n) {
			continue
		}
		info, err := os.Lstat(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		total += info.Size()
	}
	return total
}

// HF-1.

func TestMaterializeCreatesTheTempWithItsFinalModeAndNeverWritesMetadataLater(t *testing.T) {
	s, _ := newStore(t)
	ss := newSession(t)
	put(t, s, testID(100), "payload")
	checked := false
	ss.root.hook = func(step string) {
		if step != "temp" {
			return
		}
		checked = true
		info, err := os.Lstat(findTemp(t, filepath.Join(ss.dir, "attachments")))
		if err != nil || info.Mode().Perm() != copyMode {
			t.Errorf("the temporary file is not created with its final mode: %v %v", info, err)
		}
	}
	if _, err := materialize(t, s, ss, NewTurnBudget(100), testID(100), "a.txt", false); err != nil || !checked {
		t.Fatalf("%v (checked %v)", err, checked)
	}
}

func TestMaterializeRefusesWhenTheTempIsMovedAwayMidOperation(t *testing.T) {
	s, _ := newStore(t)
	ss := newSession(t)
	put(t, s, testID(101), "payload")
	elsewhere := filepath.Join(ss.dir, "elsewhere")
	ss.root.hook = func(step string) {
		if step != "written" {
			return
		}
		if err := os.MkdirAll(elsewhere, 0o700); err != nil {
			t.Error(err)
			return
		}
		tmp := findTemp(t, filepath.Join(ss.dir, "attachments"))
		if err := os.Rename(tmp, filepath.Join(elsewhere, "taken")); err != nil {
			t.Error(err)
		}
	}
	b := NewTurnBudget(100)
	c, err := materialize(t, s, ss, b, testID(101), "a.txt", false)
	if !errors.Is(err, ErrMaterializationTampered) || c.RelPath != "" || b.Used() != 0 {
		t.Fatalf("got %+v %v (budget %d)", c, err, b.Used())
	}
	if n := names(t, filepath.Join(ss.dir, "attachments")); len(n) != 0 {
		t.Fatalf("attachments holds %v", n)
	}
}

func TestMaterializeRefusesAHardLinkOrAFifoPlantedAtTheTempName(t *testing.T) {
	for _, kind := range []string{"hardlink", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			s, _ := newStore(t)
			ss := newSession(t)
			put(t, s, testID(102), "payload")
			write(t, filepath.Join(ss.dir, "agents-own.txt"), "AGENT")
			ss.root.hook = func(step string) {
				if step != "written" {
					return
				}
				tmp := findTemp(t, filepath.Join(ss.dir, "attachments"))
				if err := os.Remove(tmp); err != nil {
					t.Error(err)
					return
				}
				switch kind {
				case "hardlink":
					if err := os.Link(filepath.Join(ss.dir, "agents-own.txt"), tmp); err != nil {
						t.Error(err)
					}
				case "fifo":
					if err := syscall.Mkfifo(tmp, 0o600); err != nil {
						t.Error(err)
					}
				}
			}
			b := NewTurnBudget(100)
			done := make(chan error, 1)
			var c Copy
			go func() {
				var err error
				c, err = materialize(t, s, ss, b, testID(102), "a.txt", false)
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, ErrMaterializationTampered) || c.RelPath != "" || b.Used() != 0 {
					t.Fatalf("got %+v %v (budget %d)", c, err, b.Used())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("a planted FIFO held the host")
			}
			if got := read(t, filepath.Join(ss.dir, "agents-own.txt")); got != "AGENT" {
				t.Fatalf("the agent's file changed: %q", got)
			}
		})
	}
}

func TestMaterializeRefusesWhenAttachmentsIsMovedOutAndReplacedAfterPublication(t *testing.T) {
	s, _ := newStore(t)
	ss := newSession(t)
	put(t, s, testID(103), "payload")
	ss.root.hook = func(step string) {
		if step != "published" {
			return
		}
		if err := os.Rename(filepath.Join(ss.dir, "attachments"), filepath.Join(ss.dir, "moved")); err != nil {
			t.Error(err)
			return
		}
		if err := os.Mkdir(filepath.Join(ss.dir, "attachments"), 0o700); err != nil {
			t.Error(err)
		}
	}
	b := NewTurnBudget(100)
	c, err := materialize(t, s, ss, b, testID(103), "a.txt", false)
	if !errors.Is(err, ErrMaterializationTampered) || c.RelPath != "" || b.Used() != 0 {
		t.Fatalf("got %+v %v (budget %d)", c, err, b.Used())
	}
}

// HF-2.

type stallReader struct {
	first   []byte
	sent    bool
	stalled chan struct{}
	release chan struct{}
}

func (r *stallReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, r.first), nil
	}
	close(r.stalled)
	<-r.release
	return 0, io.EOF
}

func TestSweepNeverDeletesTheTempOfAPutInProgress(t *testing.T) {
	s, dir := newStore(t)
	r := &stallReader{first: []byte("partial"), stalled: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := s.Put(context.Background(), testID(110), r, 1<<20)
		done <- err
	}()
	<-r.stalled
	temp := findTemp(t, dir)
	old := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(temp, old, old); err != nil {
		t.Fatal(err)
	}
	res, err := s.Sweep(SweepInput{Now: time.Now()})
	if err != nil || res.TempRemoved != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Lstat(temp); err != nil {
		t.Fatal("the temporary file of a live Put was removed")
	}
	close(r.release)
	if err := <-done; err != nil {
		t.Fatalf("the stalled Put failed: %v", err)
	}
	if got := read(t, filepath.Join(dir, testID(110))); got != "partial" {
		t.Fatalf("stored %q", got)
	}
}

// HF-3.

func TestSweepNeverAssignsAnOldCompositionToTheAccounting(t *testing.T) {
	s, dir := newStore(t)
	put(t, s, testID(120), "12345")
	put(t, s, testID(121), "123456789")
	hooked := false
	s.afterList = func() {
		if hooked {
			return
		}
		hooked = true
		put(t, s, testID(122), "1234567")             // a parallel Put that the listing did not see
		if err := s.Remove(testID(121)); err != nil { // and a parallel Remove
			t.Error(err)
		}
	}
	res, err := s.Sweep(SweepInput{Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if want := diskBytes(t, dir); s.Used() != want || res.UsedBytes != want {
		t.Fatalf("accounting %d (result %d), disk %d", s.Used(), res.UsedBytes, want)
	}
	// The limit is enforced against the true figure.
	s.mu.Lock()
	s.cfg.MaxTotalBytes = diskBytes(t, dir)
	s.mu.Unlock()
	if _, err := s.Put(context.Background(), testID(123), strings.NewReader("x"), 10); !errors.Is(err, ErrStoreFull) {
		t.Fatalf("got %v", err)
	}
}

// HF-4.

func TestStoreDirectoryHasOneOwner(t *testing.T) {
	s, dir := newStore(t)
	if _, err := OpenStore(Config{Dir: dir}); !errors.Is(err, ErrStoreInUse) {
		t.Fatalf("a second store on one directory: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := OpenStore(Config{Dir: dir})
	if err != nil {
		t.Fatalf("after Close: %v", err)
	}
	_ = s2.Close()
}

// TestHelperHoldStore is the child of TestStoreDirectoryIsOwnedAcrossProcesses; it does nothing in a normal run.
func TestHelperHoldStore(_ *testing.T) {
	dir := os.Getenv("HOSTFILES_HELPER_STORE")
	if dir == "" {
		return
	}
	s, err := OpenStore(Config{Dir: dir})
	if err != nil {
		fmt.Println("error:", err)
		os.Exit(1)
	}
	fmt.Println("ready")
	_, _ = io.Copy(io.Discard, os.Stdin)
	_ = s.Close()
	os.Exit(0)
}

func TestStoreDirectoryIsOwnedAcrossProcesses(t *testing.T) {
	dir := filepath.Join(tempRoot(t), "store")
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldStore$")
	cmd.Env = append(os.Environ(), "HOSTFILES_HELPER_STORE="+dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("child said %q (%v)", line, err)
	}
	if _, err := OpenStore(Config{Dir: dir}); !errors.Is(err, ErrStoreInUse) {
		t.Fatalf("a store of another process: %v", err)
	}
	_ = in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(Config{Dir: dir})
	if err != nil {
		t.Fatalf("after the owner exited: %v", err)
	}
	_ = s.Close()
}

// HF-5.

func TestSweepDoesNotApplyAStaleAgeToAnIDPutAgainAfterTheListing(t *testing.T) {
	s, dir := newStore(t)
	id := testID(130)
	put(t, s, id, "old orphan")
	age(t, filepath.Join(dir, id), 48*time.Hour)
	hooked := false
	s.afterList = func() {
		if hooked {
			return
		}
		hooked = true
		if err := s.Remove(id); err != nil {
			t.Error(err)
		}
		put(t, s, id, "a new publication")
	}
	res, err := s.Sweep(SweepInput{Now: time.Now(), Known: func(string) bool { return false }})
	if err != nil || res.OrphansRemoved != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if got := read(t, filepath.Join(dir, id)); got != "a new publication" {
		t.Fatalf("the new publication was deleted or changed: %q", got)
	}
	if s.Used() != diskBytes(t, dir) {
		t.Fatalf("accounting %d, disk %d", s.Used(), diskBytes(t, dir))
	}
}

// HF-6.

func TestARepeatedPutSyncsTheDirectoryAgainAfterAFailedSync(t *testing.T) {
	s, _ := newStore(t)
	calls := 0
	s.syncDirFn = func(int) error {
		calls++
		if calls == 1 {
			return unix.EIO
		}
		return nil
	}
	id := testID(140)
	if _, err := s.Put(context.Background(), id, strings.NewReader("data"), 10); err == nil {
		t.Fatal("a failed directory sync was reported as success")
	}
	res, err := s.Put(context.Background(), id, strings.NewReader("data"), 10)
	if err != nil || !res.Reused || calls != 2 {
		t.Fatalf("%+v %v (syncs %d)", res, err, calls)
	}
	if s.Used() != 4 {
		t.Fatalf("used %d", s.Used())
	}
}

func TestAHalfDoneLinkFallbackIsAPublicationWithAccountingAndSync(t *testing.T) {
	s, dir := newStore(t)
	syncs := 0
	s.syncDirFn = func(int) error { syncs++; return nil }
	// The link succeeded and the unlink of the temporary name failed.
	s.publishFn = func(dirfd int, from, to string) publishOutcome {
		if err := unix.Linkat(dirfd, from, dirfd, to, 0); err != nil {
			return publishOutcome{err: err}
		}
		return publishOutcome{published: true, cleanup: unix.EIO}
	}
	id := testID(141)
	res, err := s.Put(context.Background(), id, strings.NewReader("data"), 10)
	if err != nil || res.Size != 4 {
		t.Fatalf("%+v %v", res, err)
	}
	if s.Used() != 4 || syncs != 1 {
		t.Fatalf("used %d, syncs %d", s.Used(), syncs)
	}
	if n := names(t, dir); len(n) != 1 || n[0] != id {
		t.Fatalf("the leftover temporary name was not dropped: %v", n)
	}
}

func TestLinkPublishNeverReplaces(t *testing.T) {
	dir := tempRoot(t)
	fd, err := openat(unix.AT_FDCWD, dir, dirFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd) //nolint:errcheck // test
	write(t, filepath.Join(dir, "from"), "new")
	write(t, filepath.Join(dir, "to"), "old")
	if out := linkPublish(fd, "from", "to"); out.published || !errors.Is(out.err, unix.EEXIST) {
		t.Fatalf("%+v", out)
	}
	if read(t, filepath.Join(dir, "to")) != "old" {
		t.Fatal("replaced")
	}
	_ = os.Remove(filepath.Join(dir, "to"))
	if out := linkPublish(fd, "from", "to"); !out.published || out.cleanup != nil || out.err != nil {
		t.Fatalf("%+v", out)
	}
	if _, err := os.Lstat(filepath.Join(dir, "from")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the old name stayed")
	}
}

func TestANewStoreDirectoryIsDurableTogetherWithItsParents(t *testing.T) {
	base := tempRoot(t)
	dir := filepath.Join(base, "x", "y", "store")
	var synced []string
	s, err := openStore(Config{Dir: dir}, openHooks{syncPath: func(p string) error { synced = append(synced, p); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // test
	got := map[string]bool{}
	for _, p := range synced {
		got[p] = true
	}
	for _, want := range []string{base, filepath.Join(base, "x"), filepath.Join(base, "x", "y"), dir} {
		if !got[want] {
			t.Errorf("%s was not synced (synced %v)", want, synced)
		}
	}
}

// HF-8.

func TestAFullStoreStillReusesAnExistingID(t *testing.T) {
	s, _ := newStore(t, func(c *Config) { c.MaxTotalBytes = 4 })
	id := testID(150)
	put(t, s, id, "data")
	res, err := s.Put(context.Background(), id, strings.NewReader("data"), 10)
	if err != nil || !res.Reused {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := s.Put(context.Background(), id, strings.NewReader("DATA"), 10); !errors.Is(err, ErrIDConflict) {
		t.Fatalf("other bytes under a stored id: %v", err)
	}
	if _, err := s.Put(context.Background(), testID(151), strings.NewReader("data"), 10); !errors.Is(err, ErrStoreFull) {
		t.Fatalf("a new id in a full store: %v", err)
	}
	if s.Used() != 4 || s.pending != 0 {
		t.Fatalf("used %d pending %d", s.Used(), s.pending)
	}
}

// HF-10.

func TestTheAcceptedMinimumRetentionsAreFloors(t *testing.T) {
	s, dir := newStore(t, func(c *Config) { c.TempMaxAge = time.Second; c.OrphanMaxAge = time.Minute })
	if s.cfg.TempMaxAge != DefaultTempMaxAge || s.cfg.OrphanMaxAge != DefaultOrphanMaxAge {
		t.Fatalf("%+v", s.cfg)
	}
	id := testID(160)
	put(t, s, id, "x")
	age(t, filepath.Join(dir, id), 12*time.Hour)
	temp := filepath.Join(dir, tempPrefix+"half")
	write(t, temp, "half")
	age(t, temp, 30*time.Minute)
	res, err := s.Sweep(SweepInput{Now: time.Now(), Known: func(string) bool { return false }})
	if err != nil || res.TempRemoved != 0 || res.OrphansRemoved != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

// staleTail ages its temporary file at the end of the stream, as a slow source does.
type staleTail struct {
	r   io.Reader
	dir string
	t   *testing.T
}

func (s *staleTail) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if errors.Is(err, io.EOF) {
		old := time.Now().Add(-72 * time.Hour)
		if cerr := os.Chtimes(findTemp(s.t, s.dir), old, old); cerr != nil {
			s.t.Error(cerr)
		}
	}
	return n, err
}

func TestTheOrphanAgeIsMeasuredFromPublicationNotFromTheLastWrite(t *testing.T) {
	s, dir := newStore(t)
	id := testID(161)
	if _, err := s.Put(context.Background(), id, &staleTail{r: strings.NewReader("slow"), dir: dir, t: t}, 100); err != nil {
		t.Fatal(err)
	}
	info, err := s.Stat(id)
	if err != nil || time.Since(info.ModTime) > time.Minute {
		t.Fatalf("publication time %v (%v)", info.ModTime, err)
	}
	res, err := s.Sweep(SweepInput{Now: time.Now(), Known: func(string) bool { return false }})
	if err != nil || res.OrphansRemoved != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

// HF-11.

func TestACopyThatCannotBeRemovedStaysInTheBudget(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	s, _ := newStore(t)
	ss := newSession(t)
	for i := range 3 {
		put(t, s, testID(170+i), strings.Repeat("a", 40))
	}
	b := NewTurnBudget(100)
	for i, n := range []string{"one", "two"} {
		if _, err := materialize(t, s, ss, b, testID(170+i), n+".txt", false); err != nil {
			t.Fatal(err)
		}
	}
	attach := filepath.Join(ss.dir, "attachments")
	if err := os.Chmod(attach, 0o500); err != nil { // the agent forbids removals
		t.Fatal(err)
	}
	defer os.Chmod(attach, 0o700) //nolint:errcheck // let the temp dir be cleaned
	_, err := materialize(t, s, ss, b, testID(172), "three.txt", true)
	if !errors.Is(err, ErrBudget) {
		t.Fatalf("got %v", err)
	}
	if b.Used() != 80 {
		t.Fatalf("the budget wrote off bytes that are still on disk: %d", b.Used())
	}
	if info, err := os.Stat(attach); err != nil || info.Mode().Perm() != 0o500 {
		t.Fatalf("the host changed the mode of the agent's directory: %v %v", info, err)
	}
	if n := names(t, attach); len(n) != 2 {
		t.Fatalf("attachments holds %v", n)
	}
}

// reasons carry no host path.

func TestRefusalsCarryNoAbsoluteHostPath(t *testing.T) {
	base := tempRoot(t)
	write(t, filepath.Join(base, "file"), "x")
	mustSymlink(t, base, filepath.Join(base, "link"))
	var errs []error
	for _, p := range []string{filepath.Join(base, "missing"), filepath.Join(base, "link"), filepath.Join(base, "file")} {
		_, err := OpenRoot(p)
		errs = append(errs, err)
	}
	root := openRoot(t, base)
	for _, p := range []string{"missing", "link/x", "file/x", "a/../b", ".git/x", "/etc/passwd"} {
		_, err := root.OpenSource(p, Filter{}, 10)
		errs = append(errs, err)
	}
	s, _ := newStore(t)
	_, err := s.Put(context.Background(), "bad", strings.NewReader("x"), 1)
	errs = append(errs, err)
	for _, err := range errs {
		if err == nil {
			t.Fatal("expected a refusal")
		}
		var e *Error
		if !errors.As(err, &e) {
			t.Fatalf("not a typed refusal: %v", err)
		}
		if strings.Contains(err.Error(), base) || strings.Contains(e.Detail, "/private") {
			t.Errorf("a host path in %q", err.Error())
		}
	}
}
