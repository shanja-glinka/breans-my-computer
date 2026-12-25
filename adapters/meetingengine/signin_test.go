package meetingengine

import (
	"context"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

var signInTools = flag.String("meeting.signin", "", "root of an installed sign-in browser for its test; -meeting.tools when empty")

// What a person signs in with in the window is there for the meeting browser, which is the same program without a window.
func TestSignInIsReadByTheMeetingBrowser(t *testing.T) {
	root := *signInTools
	if root == "" {
		root = *meetingTools
	}
	if root == "" {
		home, _ := os.UserHomeDir()
		root, _ = ToolsRoot("", home)
	}
	tools, err := LocateSignIn(root)
	if err != nil {
		t.Skipf("no sign-in browser under %q, the profile is not tested (EnsureSignIn installs it; or -meeting.signin)", root)
	}
	program, err := tools.Browser()
	if err != nil {
		t.Fatal(err)
	}
	visited := make(chan struct{}, 1)
	cookie := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/signin":
			http.SetCookie(w, &http.Cookie{Name: "signed", Value: "yes", MaxAge: 3600, Path: "/"})
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<img src="/loaded">`))
		case "/loaded":
			visited <- struct{}{}
		case "/meeting":
			c, err := r.Cookie("signed")
			if err != nil {
				cookie <- ""
				return
			}
			cookie <- c.Value
		}
	}))
	defer srv.Close()
	profile := filepath.Join(t.TempDir(), "profile")

	// The window of the test has no screen; the end of the context closes it, as it does the real one.
	ctx, closeWindow := context.WithTimeout(context.Background(), time.Minute)
	defer closeWindow()
	ended := make(chan error, 1)
	go func() { ended <- signInAt(ctx, program, srv.URL+"/signin", profile, nil, "--headless=new") }()
	select {
	case <-visited:
	case err := <-ended:
		t.Fatal("the window ended early:", err)
	case <-ctx.Done():
		t.Fatal("the page was not opened")
	}
	if _, err := lockProfile(profile); err == nil {
		t.Error("the profile is free while the window is open")
	}
	time.Sleep(time.Second)
	closeWindow()
	if err := <-ended; err == nil {
		t.Error("a cancelled window is reported")
	}

	run, done := context.WithTimeout(context.Background(), time.Minute)
	defer done()
	b, err := webpage.Launch(run, webpage.Options{
		Executable: program, ProfileDir: profile, Lang: "en-US", Binding: bindingName, Script: pageScript("{}"), Args: []string{"--headless=new"},
		Allow: func(string) bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if err := b.Navigate(run, srv.URL+"/meeting"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-cookie:
		if got != "yes" {
			t.Fatalf("the meeting browser has %q", got)
		}
	case <-run.Done():
		t.Fatal("no request")
	}
}
