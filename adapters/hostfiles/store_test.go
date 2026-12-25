//go:build darwin || linux

package hostfiles

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPutStoresBytesAndReportsSizeAndDigest(t *testing.T) {
	s, dir := newStore(t)
	id := testID(1)
	res := put(t, s, id, "hello")
	if res.Size != 5 || res.SHA256 != sum([]byte("hello")) || res.Reused {
		t.Fatalf("got %+v", res)
	}
	if got := read(t, filepath.Join(dir, id)); got != "hello" {
		t.Fatalf("stored %q", got)
	}
	if n := names(t, dir); len(n) != 1 {
		t.Fatalf("directory holds %v", n)
	}
	info, err := s.Stat(id)
	if err != nil || info.Size != 5 {
		t.Fatalf("stat %+v %v", info, err)
	}
	f, err := s.Open(id)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(f)
	_ = f.Close()
	if string(b) != "hello" {
		t.Fatalf("open read %q", b)
	}
	if err := s.Remove(id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stat(id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after remove: %v", err)
	}
	if err := s.Remove(id); err != nil {
		t.Fatalf("second remove: %v", err)
	}
	if s.Used() != 0 {
		t.Fatalf("used %d", s.Used())
	}
}

func TestPutRefusesBadIDs(t *testing.T) {
	s, dir := newStore(t)
	for _, id := range []string{"", "../escape", strings.ToUpper(testID(0xabcdef)), ".tmp-1"} {
		if _, err := s.Put(context.Background(), id, strings.NewReader("x"), 10); !errors.Is(err, ErrInvalidID) {
			t.Errorf("%q: %v", id, err)
		}
	}
	if n := names(t, dir); len(n) != 0 {
		t.Fatalf("directory holds %v", n)
	}
}

func TestPutSameBytesReusesAndOtherBytesConflictWithoutOverwrite(t *testing.T) {
	s, dir := newStore(t)
	id := testID(2)
	first := put(t, s, id, "canonical")
	again, err := s.Put(context.Background(), id, strings.NewReader("canonical"), 100)
	if err != nil || !again.Reused || again.SHA256 != first.SHA256 || again.Size != first.Size {
		t.Fatalf("reuse: %+v %v", again, err)
	}
	if _, err := s.Put(context.Background(), id, strings.NewReader("different"), 100); !errors.Is(err, ErrIDConflict) {
		t.Fatalf("conflict: %v", err)
	}
	if got := read(t, filepath.Join(dir, id)); got != "canonical" {
		t.Fatalf("canonical bytes changed to %q", got)
	}
	if n := names(t, dir); len(n) != 1 {
		t.Fatalf("temporary file left: %v", n)
	}
	if s.Used() != int64(len("canonical")) {
		t.Fatalf("used %d", s.Used())
	}
}

func TestConcurrentPutsOfOneIDDifferentContentExactlyOneWins(t *testing.T) {
	s, dir := newStore(t)
	id := testID(3)
	const n = 16
	results := make([]PutResult, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			results[i], errs[i] = s.Put(context.Background(), id, strings.NewReader("content-"+strings.Repeat("x", i)), 1<<10)
		})
	}
	close(start)
	wg.Wait()
	winner := -1
	for i, err := range errs {
		switch {
		case err == nil:
			if winner >= 0 {
				t.Fatalf("two winners: %d and %d", winner, i)
			}
			winner = i
		case !errors.Is(err, ErrIDConflict):
			t.Fatalf("put %d: %v", i, err)
		}
	}
	if winner < 0 {
		t.Fatal("no winner")
	}
	stored := read(t, filepath.Join(dir, id))
	if sum([]byte(stored)) != results[winner].SHA256 {
		t.Fatal("the stored bytes are not the winner's")
	}
	if n := names(t, dir); len(n) != 1 {
		t.Fatalf("directory holds %v", n)
	}
}

func TestConcurrentPutsOfSameBytesAllSucceedOneWrites(t *testing.T) {
	s, _ := newStore(t)
	id := testID(4)
	var wg sync.WaitGroup
	var mu sync.Mutex
	fresh := 0
	for range 8 {
		wg.Go(func() {
			res, err := s.Put(context.Background(), id, strings.NewReader("same"), 100)
			if err != nil {
				t.Error(err)
				return
			}
			if !res.Reused {
				mu.Lock()
				fresh++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if fresh != 1 {
		t.Fatalf("%d fresh writes", fresh)
	}
}

func TestPutBeyondLimitIsRefusedAndNothingIsPublished(t *testing.T) {
	s, dir := newStore(t)
	_, err := s.Put(context.Background(), testID(5), endless{}, 1000)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("got %v", err)
	}
	if n := names(t, dir); len(n) != 0 {
		t.Fatalf("directory holds %v", n)
	}
	if s.pending != 0 || s.Used() != 0 {
		t.Fatalf("accounting: pending %d used %d", s.pending, s.Used())
	}
	// Exactly the limit is fine.
	if _, err := s.Put(context.Background(), testID(6), strings.NewReader(strings.Repeat("a", 1000)), 1000); err != nil {
		t.Fatal(err)
	}
}

func TestPutHonoursCancellationAndLeavesNoTemp(t *testing.T) {
	s, dir := newStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Put(ctx, testID(7), strings.NewReader("x"), 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if n := names(t, dir); len(n) != 0 {
		t.Fatalf("directory holds %v", n)
	}
}

func TestCaptureStoresTheBytesItReadsAndDescribesThem(t *testing.T) {
	s, _ := newStore(t)
	base := tempRoot(t)
	content := strings.Repeat("0123456789", 20000)
	write(t, filepath.Join(base, "dir", "big.txt"), content)
	root := openRoot(t, base)
	res, err := s.Capture(context.Background(), root, "dir/big.txt", testID(8), Filter{}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.Open(testID(8))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(f)
	_ = f.Close()
	if res.Size != int64(len(b)) || res.SHA256 != sum(b) || string(b) != content {
		t.Fatalf("size/digest disagree with the stored bytes: %+v (%d bytes stored)", res, len(b))
	}
}

func TestCaptureRefusesASourceThatChangesDuringTheCopy(t *testing.T) {
	s, dir := newStore(t)
	base := tempRoot(t)
	path := filepath.Join(base, "grow.txt")
	write(t, path, "start")
	root := openRoot(t, base)
	s.afterStage = func() {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = f.WriteString("more")
		_ = f.Close()
	}
	_, err := s.Capture(context.Background(), root, "grow.txt", testID(9), Filter{}, 1<<20)
	if !errors.Is(err, ErrSourceChanged) {
		t.Fatalf("got %v", err)
	}
	if n := names(t, dir); len(n) != 0 {
		t.Fatalf("directory holds %v", n)
	}
	if s.pending != 0 {
		t.Fatalf("pending %d", s.pending)
	}
}

func TestCaptureRefusesBeyondTheLimitWhileReadingAGrowingSource(t *testing.T) {
	s, dir := newStore(t)
	base := tempRoot(t)
	write(t, filepath.Join(base, "a.txt"), "12345")
	root := openRoot(t, base)
	if _, err := s.Capture(context.Background(), root, "a.txt", testID(10), Filter{}, 4); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("got %v", err)
	}
	if n := names(t, dir); len(n) != 0 {
		t.Fatalf("directory holds %v", n)
	}
}

func TestCrashLeavesNoCanonicalLossAndSweeperRemovesTheTempAfterAnHour(t *testing.T) {
	s, dir := newStore(t)
	id := testID(11)
	put(t, s, id, "keep me")
	// A crash between the temporary file and its publication leaves it behind.
	temp := filepath.Join(dir, tempPrefix+"deadbeef")
	young := filepath.Join(dir, tempPrefix+"young")
	write(t, temp, "partial")
	write(t, young, "partial")
	old := time.Now().Add(-90 * time.Minute)
	if err := os.Chtimes(temp, old, old); err != nil {
		t.Fatal(err)
	}
	res, err := s.Sweep(SweepInput{Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if res.TempRemoved != 1 {
		t.Fatalf("%+v", res)
	}
	if _, err := os.Lstat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old temp file kept")
	}
	if _, err := os.Lstat(young); err != nil {
		t.Fatal("young temp file removed")
	}
	if got := read(t, filepath.Join(dir, id)); got != "keep me" {
		t.Fatalf("canonical bytes lost: %q", got)
	}
}

func TestPutRefusesWhenTheStoreIsFull(t *testing.T) {
	s, dir := newStore(t, func(c *Config) { c.MaxTotalBytes = 10 })
	put(t, s, testID(12), "123456")
	_, err := s.Put(context.Background(), testID(13), strings.NewReader("123456"), 100)
	if !errors.Is(err, ErrStoreFull) {
		t.Fatalf("got %v", err)
	}
	if n := names(t, dir); len(n) != 1 {
		t.Fatalf("directory holds %v", n)
	}
	if s.pending != 0 {
		t.Fatalf("pending %d", s.pending)
	}
	// Room is made only by evicting a file Core confirmed.
	res, err := s.Sweep(SweepInput{Now: time.Now(), Confirmed: func(id string) bool { return id == testID(12) }, Known: func(string) bool { return true }})
	if err != nil || res.Evicted != 0 {
		t.Fatalf("under the limit nothing is evicted: %+v %v", res, err)
	}
}

func TestStoreReopenCountsPublishedBytes(t *testing.T) {
	s, dir := newStore(t)
	put(t, s, testID(14), "abcd")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := OpenStore(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close() //nolint:errcheck // test
	if s2.Used() != 4 {
		t.Fatalf("used %d", s2.Used())
	}
}

func TestOpenStoreRefusesRelativeDirectory(t *testing.T) {
	if _, err := OpenStore(Config{Dir: "relative"}); err == nil {
		t.Fatal("accepted")
	}
}
