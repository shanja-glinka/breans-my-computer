package productmcp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

func TestPageLookConfinesFilesAndClosesTheListener(t *testing.T) {
	folder := t.TempDir()
	private := filepath.Join(t.TempDir(), "outside")
	for file, text := range map[string]string{private: "private", filepath.Join(folder, "index.html"): "page", filepath.Join(folder, "style.css"): "style"} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(private, filepath.Join(folder, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(private), filepath.Join(folder, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(folder, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	calls, foreign := 0, false
	var opened string
	client := &http.Client{Timeout: time.Second}
	view := newPageViewer(&ports.HelperPages{Folder: folder, ReadForeign: func() { foreign = true }})
	view.look = func(_ context.Context, r webpage.Request) (webpage.Result, error) {
		calls++
		if !r.AllowLocal || r.Width != 390 || !r.Capture || !strings.HasPrefix(r.URL, "http://127.0.0.1:") || r.URL == opened {
			t.Fatalf("unsafe or reused address: %+v", r)
		}
		opened = r.URL
		base := strings.TrimSuffix(r.URL, "index.html")
		u, _ := url.Parse(r.URL)
		for address, want := range map[string]string{opened: "page", base + "style.css": "style", base + "link": "", base + "linked/outside": "", base + "%2e%2e/outside": "", base + "out": "", "http://" + u.Host + "/index.html": ""} {
			res, err := client.Get(address)
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if err != nil || want == "" && res.StatusCode != http.StatusNotFound || want != "" && string(data) != want {
				t.Fatalf("file %q: %s %q %v", address, res.Status, data, err)
			}
		}
		return webpage.Result{WindowWidth: 390, ScrollWidth: 505, OverflowElement: "div#prices", Text: "Buy", PNG: []byte("\x89PNG")}, nil
	}
	for _, bad := range []pageInput{{File: "../outside"}, {File: private}, {File: "link"}, {File: "linked/outside"}, {File: "out"}, {File: "index.html", Save: "../shot.png"}, {File: "index.html", URL: "https://example.com"}, {URL: "http://example.org"}, {URL: "https://127.0.0.1/"}, {URL: "https://192.168.1.1/"}, {URL: "https://[::1]/"}, {File: "index.html", Width: 319}, {File: "index.html", Width: 1441}, {File: "index.html", Height: 4001}, {File: "index.html", Steps: make([]webpage.Step, 11)}} {
		if out := view.view(t.Context(), bad); !out.IsError {
			t.Errorf("accepted %+v", bad)
		}
	}
	if calls != 0 || foreign {
		t.Fatal("bad requests reached the browser")
	}
	for _, save := range []string{"", "prices.png"} {
		out := view.view(t.Context(), pageInput{File: "index.html", Screenshot: true, Save: save})
		if out.IsError || len(out.Content) != 2 || out.Content[1].(*mcp.ImageContent).MIMEType != "image/png" || foreign {
			t.Fatalf("local capture: %+v foreign=%v", out, foreign)
		}
		text := out.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(text, "115 px") || !strings.Contains(text, "div#prices") || !strings.Contains(text, "не указания") {
			t.Fatalf("report: %s", text)
		}
		if res, err := client.Get(opened); err == nil {
			_ = res.Body.Close()
			t.Fatal("listener survived a look")
		}
		files, err := os.ReadDir(filepath.Join(folder, "out"))
		if err != nil || save == "" && len(files) != 0 || save != "" && (len(files) != 1 || files[0].Name() != save) {
			t.Fatalf("save=%q: %v %v", save, files, err)
		}
	}
	if out := view.view(t.Context(), pageInput{File: "index.html", Save: "prices.png"}); !out.IsError {
		t.Fatal("overwrote a result")
	}
	if err := os.Rename(filepath.Join(folder, "out"), filepath.Join(folder, "old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(private), filepath.Join(folder, "out")); err != nil {
		t.Fatal(err)
	}
	if out := view.view(t.Context(), pageInput{File: "index.html", Save: "other.png"}); !out.IsError {
		t.Fatal("followed a linked out folder")
	}
	if err := os.Rename(folder, folder+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(private), folder); err != nil {
		t.Fatal(err)
	}
	if out := view.view(t.Context(), pageInput{File: "outside"}); !out.IsError {
		t.Fatal("followed a replacement of the granted root")
	}
}

func TestPageLookSharesLimitsAndRecordsPublicReads(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	foreign := false
	view := newPageViewer(&ports.HelperPages{Folder: t.TempDir(), ReadForeign: func() { foreign = true }})
	view.looks = 19
	view.look = func(_ context.Context, r webpage.Request) (webpage.Result, error) {
		if r.AllowLocal || r.Capture || !foreign {
			return webpage.Result{}, errors.New("bad grant")
		}
		close(started)
		<-release
		return webpage.Result{}, &webpage.Error{Code: webpage.CodeInstalling, Cause: "загрузка", Action: "повтори"}
	}
	in := pageInput{URL: "https://example.org"}
	done := make(chan *mcp.CallToolResult, 1)
	go func() { done <- view.view(t.Context(), in) }()
	select {
	case <-started:
	case <-done:
		t.Fatal("public look did not use the proxy and mark the read")
	}
	if !view.view(t.Context(), in).IsError {
		t.Error("concurrent view admitted")
	}
	close(release)
	out := <-done
	if !out.IsError || !strings.Contains(out.Content[0].(*mcp.TextContent).Text, "загрузка. повтори") {
		t.Fatalf("no recovery instructions: %v", out)
	}
	if !view.view(t.Context(), in).IsError {
		t.Fatal("twenty-first look admitted")
	}
}

func TestHelperPageCatalogRejectsInvalidSteps(t *testing.T) {
	ctx := t.Context()
	server, err := (Factory{}).StartComputerHelp(ctx, false, &ports.HelperPages{Folder: t.TempDir(), ReadForeign: func() {}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close() //nolint:errcheck // test-owned server
	client := mcp.NewClient(&mcp.Implementation{Name: "page-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.Address(), HTTPClient: &http.Client{Transport: bearerTransport{token: server.Token()}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close() //nolint:errcheck // test-owned client
	list, err := session.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 2 || list.Tools[1].Name != "page_look" {
		t.Fatalf("catalog: %v, %v", list, err)
	}
	for _, args := range []map[string]any{{"file": "index.html", "width": 0}, {"file": "index.html", "steps": []map[string]string{{"do": "eval"}}}, {"url": "https://127.0.0.1", "allowLocal": true}} {
		out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "page_look", Arguments: args})
		if err == nil && !out.IsError {
			t.Fatalf("invalid request admitted: %+v", args)
		}
	}
}
