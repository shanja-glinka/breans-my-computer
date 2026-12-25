package webpage

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

var browserRoot = flag.String("browser.root", "", "directory of an installed browser for the tests that run it")

func testProgram(t *testing.T) string {
	t.Helper()
	root := *browserRoot
	if root == "" {
		root = Root()
	}
	tools, err := Locate(root)
	if err != nil {
		t.Skipf("no browser under %q, it is not tested (a first look installs it; or -browser.root)", root)
	}
	program, err := tools.Browser()
	if err != nil {
		t.Fatal(err)
	}
	return program
}

func testBrowser(ctx context.Context, t *testing.T) *Browser {
	t.Helper()
	b, err := Launch(ctx, Options{Executable: testProgram(t), Lang: "en-US"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return b
}

// processes returns the ids of the processes in the group of the browser, and of any that names its profile.
func processes(t *testing.T, b *Browser) []string {
	t.Helper()
	out, err := exec.CommandContext(context.Background(), "ps", "-axww", "-o", "pid=,pgid=,command=").Output()
	if err != nil {
		t.Skip("ps is not available")
	}
	var ids []string
	for l := range strings.SplitSeq(string(out), "\n") {
		f := strings.Fields(l)
		if len(f) > 2 && (f[1] == strconv.Itoa(b.pid) || strings.Contains(l, b.profile)) {
			ids = append(ids, f[0])
		}
	}
	return ids
}

func gone(t *testing.T, b *Browser) {
	t.Helper()
	for range 50 {
		if len(processes(t, b)) == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("processes of the browser outlived it: %v", processes(t, b))
}

func TestBrowserOpensNoPortAndDies(t *testing.T) {
	testProgram(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := testBrowser(ctx, t)
	ids := processes(t, b)
	if len(ids) < 2 {
		t.Fatalf("expected the browser and its children, got %v", ids)
	}
	t.Logf("%d processes of the browser", len(ids))
	if lsof, err := exec.LookPath("lsof"); err == nil {
		out, _ := exec.CommandContext(context.Background(), lsof, "-nP", "-a", "-iTCP", "-sTCP:LISTEN", "-p", strings.Join(ids, ",")).Output()
		if len(out) != 0 {
			t.Fatalf("the browser listens on TCP:\n%s", out)
		}
	}
	cancel()
	select {
	case <-b.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the browser survived its context")
	}
	gone(t, b)
	b.Close()
	if _, err := os.Stat(b.profile); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the temporary profile stayed")
	}

	// The engine dying closes the pipe: the browser must end by itself.
	b = testBrowser(context.Background(), t)
	for _, p := range b.pipes {
		_ = p.Close()
	}
	select {
	case <-b.exited:
	case <-time.After(15 * time.Second):
		t.Fatal("the browser survived the pipe")
	}
	gone(t, b)
}

func TestStalledBrowserPipeDoesNotHold(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	other, otherW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(); _ = otherW.Close() }()
	conn := newPipeConn(other, w)
	conn.limit = 100 * time.Millisecond
	c := newCDP(conn, func(Event) {})
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	if err := c.call(ctx, "", "Big", map[string]any{"v": strings.Repeat("x", 4<<20)}, nil); err == nil || ctx.Err() != nil {
		t.Fatalf("a write nobody reads: %v", err)
	}
	select {
	case <-c.dispatched:
	case <-ctx.Done():
		t.Fatal("the torn stream was not closed")
	}
}

func TestStoppedAndDeafBrowsersAreKilled(t *testing.T) {
	testProgram(t)
	ctx, done := context.WithTimeout(context.Background(), time.Minute)
	defer done()
	b := testBrowser(ctx, t)
	if err := syscall.Kill(-b.pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	b.Close()
	if d := time.Since(start); d > 8*time.Second {
		t.Fatalf("closing a stopped browser took %s", d)
	}
	if err := syscall.Kill(-b.pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("the group is still there: %v", err)
	}
	b = testBrowser(ctx, t)
	_ = b.pipes[1].Close() // the engine no longer hears the browser
	select {
	case <-b.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("a browser that cannot be heard lives on")
	}
}
