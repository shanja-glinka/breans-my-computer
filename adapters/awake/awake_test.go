package awake

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

// The sleep is held once for any number of turns, goes on through a short pause and ends after the last turn.
func TestTheSleepIsHeldOnceUntilTheLastTurnIsOver(t *testing.T) {
	dir := t.TempDir()
	starts, alive := filepath.Join(dir, "starts"), filepath.Join(dir, "alive")
	script := "echo x >> " + starts + "; echo x > " + alive + "; cat >/dev/null; rm " + alive
	k := &Keeper{commands: [][]string{{"/bin/sh", "-c", script}}, linger: 300 * time.Millisecond, log: slog.New(slog.DiscardHandler)}
	defer k.Close()
	held := func() bool { k.mu.Lock(); defer k.mu.Unlock(); return k.stop != nil }
	first, second := k.Hold(), k.Hold()
	eventually(t, "the sleep is not held", func() bool { _, err := os.Stat(alive); return err == nil })
	first()
	first()
	time.Sleep(400 * time.Millisecond)
	if !held() {
		t.Fatal("the sleep came back while a turn worked")
	}
	second()
	third := k.Hold()
	time.Sleep(400 * time.Millisecond)
	if !held() {
		t.Fatal("the sleep came back between two turns")
	}
	third()
	eventually(t, "the sleep is still held", func() bool { return !held() })
	if raw, _ := os.ReadFile(starts); strings.Count(string(raw), "x") != 1 {
		t.Fatalf("the helper was started %q", raw)
	}
}

// A refusal of the system leads to the weaker lock, and when that is refused too it is said once.
func TestARefusalIsSaidOnceAndStopsNothing(t *testing.T) {
	said := &logBuffer{}
	k := &Keeper{commands: [][]string{{"/bin/sh", "-c", "echo not allowed >&2; exit 1"}, {"/nonexistent/lock"}}, linger: time.Millisecond, log: slog.New(slog.NewTextHandler(said, nil))}
	defer k.Close()
	for range 2 {
		k.Hold()()
		eventually(t, "the hold did not end", func() bool { k.mu.Lock(); defer k.mu.Unlock(); return k.stop == nil })
	}
	release := k.Hold()
	defer release()
	eventually(t, "the refusal was not said", func() bool { return strings.Contains(said.String(), "not allowed") })
	time.Sleep(50 * time.Millisecond)
	if n := strings.Count(said.String(), "level=WARN"); n != 1 || !strings.Contains(said.String(), "/nonexistent/lock") {
		t.Fatalf("said %d times: %s", n, said.String())
	}
}
