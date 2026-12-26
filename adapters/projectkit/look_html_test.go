package projectkit

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
)

// TestLookHTML serves the selected page and assets only for the lifetime of the look.
func TestLookHTML(t *testing.T) {
	folder := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(folder, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("index.html", "home")
	write("info.htm", "info")
	write("style.css", "light")
	write("private.key", "hidden")
	if err := os.Mkdir(filepath.Join(folder, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(".git/config", "private")
	if err := os.Symlink(".git", filepath.Join(folder, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("private.key", filepath.Join(folder, "linked.css")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(folder, "private.key"), filepath.Join(folder, "hard.css")); err != nil {
		t.Fatal(err)
	}
	fetch := func(address string) (int, string, error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(data), err
	}
	var calls int
	var address string
	kit := New(nil, Tools{Look: func(_ context.Context, r PageRequest) (projectjobs.PageSeen, error) {
		calls++
		address = r.URL
		u, err := url.Parse(address)
		if err != nil || u.Hostname() != "127.0.0.1" || r.Width != 390 {
			t.Fatalf("unexpected browser request: %+v", r)
		}
		want := "home"
		if calls == 1 {
			want = "info"
			if !strings.HasSuffix(address, "/info.htm?q=1#top") || len(r.Steps) != 1 {
				t.Fatalf("lost page options: %+v", r)
			}
		} else if len(r.Steps) != 0 || r.Shot != "" {
			t.Fatalf("unexpected automatic look: %+v", r)
		}
		base := address[:strings.LastIndex(address, "/")+1]
		for target, content := range map[string]string{address: want, base + "style.css": "light"} {
			if code, got, err := fetch(target); err != nil || code != http.StatusOK || got != content {
				t.Fatalf("page %q: %d %q %v", target, code, got, err)
			}
		}
		for _, file := range []string{"private.key", ".git/config", "linked.css", "hard.css", "alias/config", "%2e%2e/style.css"} {
			if code, _, err := fetch(base + file); err != nil || code != http.StatusNotFound {
				t.Fatalf("private file %q: %d %v", file, code, err)
			}
		}
		return projectjobs.PageSeen{}, os.WriteFile(r.Cover, []byte("picture"), 0o600)
	}})
	files := projectjobs.Files{Log: filepath.Join(t.TempDir(), "log"), Cover: filepath.Join(t.TempDir(), "cover")}
	page := &projectjobs.Page{Path: "/info.htm?q=1#top", Width: 390, Steps: []projectjobs.Step{{Do: "expect", Target: "info"}}}
	req := projectjobs.Request{Kind: projectjobs.KindLook, Folder: folder, Page: page}
	if out := kit.Do(t.Context(), req, files); out.Reason != "" || out.Page == nil {
		t.Fatalf("look: %+v", out)
	}
	if _, _, err := fetch(address); err == nil {
		t.Fatal("the listener was not closed")
	}
	if err := kit.Cover(t.Context(), folder, files.Cover); err != nil || calls != 2 {
		t.Fatalf("automatic look: %d %v", calls, err)
	}
	for _, bad := range []string{"/private.key", "//another.site/index.html", "/../index.html", "/absent.html"} {
		page.Path = bad
		if out := kit.Do(t.Context(), req, files); out.Reason != projectjobs.ReasonPage {
			t.Errorf("page %q was not refused: %+v", page.Path, out)
		}
	}
	page.Path = ""
	write("package.json", `{"scripts":{"dev":"node server.js"}}`)
	if out := kit.Do(t.Context(), req, files); out.Reason != projectjobs.ReasonUnknown || !strings.Contains(out.Detail, "script") || calls != 2 {
		t.Fatalf("look skipped the declared command: %+v (%d calls)", out, calls)
	}
}
