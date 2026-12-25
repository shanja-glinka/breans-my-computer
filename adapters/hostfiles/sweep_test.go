//go:build darwin || linux

package hostfiles

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func age(t *testing.T, path string, d time.Duration) {
	t.Helper()
	when := time.Now().Add(-d)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestSweepRemovesOrphansOlderThanADayButNotKnownBusyLockedOrYoungOnes(t *testing.T) {
	s, dir := newStore(t)
	ids := map[string]string{"orphan": testID(60), "young": testID(61), "known": testID(62), "busy": testID(63), "locked": testID(64)}
	for _, id := range ids {
		put(t, s, id, "data")
	}
	for _, k := range []string{"orphan", "known", "busy", "locked"} {
		age(t, filepath.Join(dir, ids[k]), 48*time.Hour)
	}
	unlock := s.locks.lock(ids["locked"])
	defer unlock()
	res, err := s.Sweep(SweepInput{
		Now:   time.Now(),
		Known: func(id string) bool { return id == ids["known"] },
		Busy:  func(id string) bool { return id == ids["busy"] },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.OrphansRemoved != 1 || res.FreedBytes != 4 {
		t.Fatalf("%+v", res)
	}
	for k, id := range ids {
		if got, want := exists(filepath.Join(dir, id)), k != "orphan"; got != want {
			t.Errorf("%s: exists=%v", k, got)
		}
	}
	if s.Used() != 16 {
		t.Fatalf("used %d", s.Used())
	}
}

func TestSweepIgnoresForeignNamesAndNonRegularEntries(t *testing.T) {
	s, dir := newStore(t)
	write(t, filepath.Join(dir, "notes.txt"), "foreign")
	if err := os.Mkdir(filepath.Join(dir, testID(65)), 0o700); err != nil {
		t.Fatal(err)
	}
	age(t, filepath.Join(dir, "notes.txt"), 100*time.Hour)
	if _, err := s.Sweep(SweepInput{Now: time.Now(), Known: func(string) bool { return false }}); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(dir, "notes.txt")) || !exists(filepath.Join(dir, testID(65))) {
		t.Fatal("a foreign entry was removed")
	}
}

func TestSweepEvictionOrderAndConfirmedOnly(t *testing.T) {
	s, dir := newStore(t)
	a, b, c, d := testID(70), testID(71), testID(72), testID(73)
	for _, id := range []string{a, b, c, d} {
		put(t, s, id, "0123456789")
	}
	base := time.Now()
	s.mu.Lock()
	s.lastUsed[a] = base.Add(-4 * time.Hour)
	s.lastUsed[b] = base.Add(-3 * time.Hour)
	s.lastUsed[c] = base.Add(-2 * time.Hour)
	s.lastUsed[d] = base.Add(-1 * time.Hour)
	s.cfg.MaxTotalBytes = 25
	s.mu.Unlock()
	age(t, filepath.Join(dir, a), time.Hour*5)
	// a is oldest but not confirmed by Core; b is unconfirmed too; c and d are confirmed.
	res, err := s.Sweep(SweepInput{
		Now:       base,
		Known:     func(string) bool { return true },
		Confirmed: func(id string) bool { return id == c || id == d },
	})
	if err != nil {
		t.Fatal(err)
	}
	// 40 held, 25 allowed: c (older confirmed) goes, 30 remain, still over: d goes, 20 remain.
	if res.Evicted != 2 || res.UsedBytes != 20 || res.OverLimit {
		t.Fatalf("%+v", res)
	}
	if !exists(filepath.Join(dir, a)) || !exists(filepath.Join(dir, b)) || exists(filepath.Join(dir, c)) || exists(filepath.Join(dir, d)) {
		t.Fatal("unconfirmed files must stay and confirmed ones go")
	}
}

func TestSweepEvictsLeastRecentlyUsedAmongConfirmed(t *testing.T) {
	s, dir := newStore(t)
	a, b, c := testID(74), testID(75), testID(76)
	for _, id := range []string{a, b, c} {
		put(t, s, id, "0123456789")
	}
	base := time.Now()
	s.mu.Lock()
	s.cfg.MaxTotalBytes = 20
	s.lastUsed[a] = base.Add(-1 * time.Hour)
	s.lastUsed[b] = base.Add(-3 * time.Hour)
	s.lastUsed[c] = base.Add(-2 * time.Hour)
	s.mu.Unlock()
	// Opening a keeps it fresh.
	f, err := s.Open(a)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	all := func(string) bool { return true }
	res, err := s.Sweep(SweepInput{Now: time.Now(), Known: all, Confirmed: all})
	if err != nil || res.Evicted != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if exists(filepath.Join(dir, b)) || !exists(filepath.Join(dir, a)) || !exists(filepath.Join(dir, c)) {
		t.Fatal("the least recently used file must go")
	}
}

func TestSweepPerWorkLimitAndNothingConfirmedMeansOverLimit(t *testing.T) {
	s, dir := newStore(t)
	w1a, w1b, w2 := testID(80), testID(81), testID(82)
	for _, id := range []string{w1a, w1b, w2} {
		put(t, s, id, "0123456789")
	}
	base := time.Now()
	s.mu.Lock()
	s.cfg.MaxWorkBytes = 15
	s.lastUsed[w1a] = base.Add(-2 * time.Hour)
	s.lastUsed[w1b] = base.Add(-1 * time.Hour)
	s.lastUsed[w2] = base.Add(-3 * time.Hour)
	s.mu.Unlock()
	work := func(id string) string {
		if id == w2 {
			return "w2"
		}
		return "w1"
	}
	all := func(string) bool { return true }
	res, err := s.Sweep(SweepInput{Now: base, Known: all, WorkOf: work})
	if err != nil || res.Evicted != 0 || !res.OverLimit {
		t.Fatalf("nothing confirmed: %+v %v", res, err)
	}
	res, err = s.Sweep(SweepInput{Now: base, Known: all, WorkOf: work, Confirmed: all})
	if err != nil || res.Evicted != 1 || res.OverLimit {
		t.Fatalf("%+v %v", res, err)
	}
	if exists(filepath.Join(dir, w1a)) || !exists(filepath.Join(dir, w1b)) || !exists(filepath.Join(dir, w2)) {
		t.Fatal("only the least recently used file of the overfull work goes")
	}
}

func TestSweepNeverEvictsBusyConfirmedFileAndPutRefusesWhileFull(t *testing.T) {
	s, _ := newStore(t, func(c *Config) { c.MaxTotalBytes = 10 })
	id := testID(90)
	put(t, s, id, "0123456789")
	all := func(string) bool { return true }
	res, err := s.Sweep(SweepInput{Now: time.Now(), Known: all, Confirmed: all, Busy: all})
	if err != nil || res.Evicted != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	_, err = s.Put(context.Background(), testID(91), strings.NewReader("x"), 10)
	if !errors.Is(err, ErrStoreFull) {
		t.Fatalf("got %v", err)
	}
	// Once Core confirms the stored file, the sweep makes room only if the limit is exceeded, so shrink it.
	s.mu.Lock()
	s.cfg.MaxTotalBytes = 5
	s.mu.Unlock()
	res, err = s.Sweep(SweepInput{Now: time.Now(), Known: all, Confirmed: all})
	if err != nil || res.Evicted != 1 {
		t.Fatalf("%+v %v", res, err)
	}
}
