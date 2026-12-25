//go:build live

package meetingengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

// TestLiveSignInInstall downloads the full browser from its authors and checks that this computer runs both sets.
func TestLiveSignInInstall(t *testing.T) {
	tools, _ := liveTools(t)
	root := filepath.Join(*liveDir, "tools")
	ctx, done := context.WithTimeout(context.Background(), 30*time.Minute)
	defer done()
	start := time.Now()
	full, err := EnsureSignIn(ctx, root, webpage.Client(), func(l string) { t.Log(l) })
	if err != nil {
		t.Fatal(err)
	}
	t.Log("installed in", time.Since(start).Round(time.Second), full.Dir)
	start = time.Now()
	if err := tools.Check(ctx); err != nil {
		t.Fatal(err)
	}
	t.Log("the meeting programs run:", time.Since(start).Round(time.Millisecond))
	start = time.Now()
	if err := full.Check(ctx); err != nil {
		t.Fatal(err)
	}
	t.Log("the full browser runs:", time.Since(start).Round(time.Millisecond))
}

// ownWindows are the windows of the processes started with the profile: number and size only.
func ownWindows(t *testing.T, profile string) []string {
	t.Helper()
	pids, _ := exec.Command("/usr/bin/pgrep", "-f", "user-data-dir="+profile).Output() //nolint:gosec // a fixed program
	const script = `ObjC.import('CoreGraphics');
function run(argv) {
  const list = ObjC.deepUnwrap(ObjC.castRefToObject($.CGWindowListCopyWindowInfo($.kCGWindowListOptionOnScreenOnly, $.kCGNullWindowID)));
  return JSON.stringify(list.filter((w) => argv.includes(String(w.kCGWindowOwnerPID)) && w.kCGWindowLayer === 0 &&
    w.kCGWindowBounds.Height >= 100).map((w) => String(w.kCGWindowNumber)));
}`
	out, err := exec.Command("/usr/bin/osascript", append([]string{"-l", "JavaScript", "-e", script}, strings.Fields(string(pids))...)...).Output() //nolint:gosec // a fixed program
	if err != nil {
		t.Log(err)
		return nil
	}
	var ids []string
	_ = json.Unmarshal(out, &ids)
	return ids
}

// TestLiveSignInWindow opens the real sign-in pages in a visible window, takes a picture of that window alone and closes it
// by ending the context. Nothing is typed and nobody signs in.
func TestLiveSignInWindow(t *testing.T) {
	tools, err := LocateSignIn(filepath.Join(*liveDir, "tools"))
	if err != nil {
		t.Skip(err)
	}
	for _, p := range []Platform{Zoom, Meet} {
		t.Run(string(p), func(t *testing.T) {
			profile := filepath.Join(*liveDir, "signin-"+string(p))
			_ = os.RemoveAll(profile)
			defer func() { _ = os.RemoveAll(profile) }()
			ctx, closeWindow := context.WithTimeout(context.Background(), time.Minute)
			defer closeWindow()
			ended := make(chan error, 1)
			go func() { ended <- SignIn(ctx, tools, p, profile) }()
			time.Sleep(12 * time.Second)
			ids := ownWindows(t, profile)
			t.Log("windows", ids)
			for i, id := range ids {
				shot := filepath.Join(*liveDir, "shots", fmt.Sprintf("signin-%s-%d.png", p, i))
				if out, err := exec.Command("/usr/sbin/screencapture", "-x", "-o", "-l", id, shot).CombinedOutput(); err != nil { //nolint:gosec // a fixed program
					t.Log(string(out), err)
				} else {
					t.Log("picture", shot)
				}
			}
			start := time.Now()
			closeWindow()
			err := <-ended
			left, _ := exec.Command("/usr/bin/pgrep", "-f", "user-data-dir="+profile).Output() //nolint:gosec // a fixed program
			t.Log("closed in", time.Since(start).Round(time.Millisecond), err, "processes left:", len(strings.Fields(string(left))))
			if !errors.Is(err, context.Canceled) || len(left) != 0 {
				t.Error("not closed cleanly")
			}
		})
	}
}

// TestLiveWindowClose closes a visible window the way its owner does (the page of the test closes itself) and expects the
// wait to end by itself.
func TestLiveWindowClose(t *testing.T) {
	tools, err := LocateSignIn(filepath.Join(*liveDir, "tools"))
	if err != nil {
		t.Skip(err)
	}
	program, err := tools.Browser()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<title>sign-in check</title><h1>local check, closes itself</h1><script>setTimeout(()=>window.close(),5000)</script>"))
	}))
	defer srv.Close()
	profile := filepath.Join(*liveDir, "signin-close")
	_ = os.RemoveAll(profile)
	defer func() { _ = os.RemoveAll(profile) }()
	ctx, done := context.WithTimeout(context.Background(), time.Minute)
	defer done()
	start := time.Now()
	if err := signInAt(ctx, program, srv.URL, profile, nil); err != nil {
		t.Fatal(err)
	}
	t.Log("the wait ended", time.Since(start).Round(time.Second), "after the start; the page closed itself after 5s")
}
