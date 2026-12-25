package webpage

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/videoengine"
)

type served map[string][]byte

func (s served) RoundTrip(r *http.Request) (*http.Response, error) {
	body, ok := s[r.URL.String()]
	if !ok {
		return &http.Response{StatusCode: http.StatusNotFound, Status: "404", Body: http.NoBody, Request: r}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Status: "200", Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func zipOf(t *testing.T, files map[string]string, links ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, body := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte(body))
	}
	for _, name := range links {
		h := &zip.FileHeader{Name: name}
		h.SetMode(os.ModeSymlink | 0o777)
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte("/etc/passwd"))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestInstallTakesOnlyWhatThePinSays(t *testing.T) {
	body := zipOf(t, map[string]string{"d/shell": "program", "d/locales/ru.pak": "data", "other/x": "not taken"})
	const url = "https://storage.googleapis.com/b/shell.zip"
	const model = "https://github.com/a/model.onnx"
	archive := videoengine.Archive{
		URL: url, SHA256: sum(body), Size: int64(len(body)), Kind: KindZip,
		Trees:   []videoengine.Tree{{From: "d", To: "browser"}},
		Members: []videoengine.Member{{From: "d/shell", To: "browser/shell", SHA256: sum([]byte("program")), Exec: true}},
	}
	plain := videoengine.Archive{
		URL: model, SHA256: sum([]byte("weights")), Size: 7, Kind: KindFile,
		Members: []videoengine.Member{{To: "models/m.onnx", SHA256: sum([]byte("weights"))}},
	}
	client := &http.Client{Transport: served{url: body, model: []byte("weights")}}
	root := t.TempDir()
	dir, err := Install(context.Background(), Set{root, "test", "t", "test", []videoengine.Archive{archive, plain}}, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := Toolset{Dir: dir}
	for rel, want := range map[string]string{"browser/shell": "program", "browser/locales/ru.pak": "data", "models/m.onnx": "weights"} {
		if got, err := os.ReadFile(filepath.Join(tools.Dir, rel)); err != nil || string(got) != want {
			t.Errorf("%s = %q %v", rel, got, err)
		}
	}
	if st, err := os.Stat(filepath.Join(tools.Dir, "browser", "shell")); err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("the program is not executable: %v %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(tools.Dir, "other", "x")); err == nil {
		t.Error("a file outside the pin was taken")
	}

	bad := map[string]func(a videoengine.Archive) (videoengine.Archive, []byte){
		"archive digest": func(a videoengine.Archive) (videoengine.Archive, []byte) {
			a.SHA256 = strings.Repeat("0", 64)
			return a, body
		},
		"archive size": func(a videoengine.Archive) (videoengine.Archive, []byte) { a.Size--; return a, body },
		"member digest": func(a videoengine.Archive) (videoengine.Archive, []byte) {
			a.Members = []videoengine.Member{{From: "d/shell", To: "browser/shell", SHA256: strings.Repeat("0", 64)}}
			return a, body
		},
		"missing member": func(a videoengine.Archive) (videoengine.Archive, []byte) {
			a.Members = append(a.Members, videoengine.Member{From: "d/none", To: "browser/none"})
			return a, body
		},
		"name leaving the tree": func(a videoengine.Archive) (videoengine.Archive, []byte) {
			b := zipOf(t, map[string]string{"d/shell": "program", "d/../../escape": "x"})
			a.SHA256, a.Size = sum(b), int64(len(b))
			return a, b
		},
		"link": func(a videoengine.Archive) (videoengine.Archive, []byte) {
			b := zipOf(t, map[string]string{"d/shell": "program"}, "d/link")
			a.SHA256, a.Size = sum(b), int64(len(b))
			return a, b
		},
	}
	for name, change := range bad {
		a, b := change(archive)
		dir := t.TempDir()
		_, err := Install(context.Background(), Set{dir, "test", "t", "test", []videoengine.Archive{a}}, &http.Client{Transport: served{url: b}}, nil)
		if err == nil {
			t.Errorf("%s: installed", name)
		}
		// Only the lock of the installer stays.
		if left, _ := os.ReadDir(dir); len(left) != 1 || left[0].Name() != ".install.lock" {
			t.Errorf("%s: left behind %v", name, left)
		}
	}
}

func TestTarTakesMembersOnly(t *testing.T) {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, f := range [][2]string{{"m/model", "weights"}, {"../escape", "x"}} {
		_ = w.WriteHeader(&tar.Header{Name: f[0], Size: int64(len(f[1])), Mode: 0o644, Typeflag: tar.TypeReg})
		_, _ = w.Write([]byte(f[1]))
	}
	_ = w.Close()
	dir := t.TempDir()
	a := videoengine.Archive{Members: []videoengine.Member{{From: "m/model", To: "models/model", SHA256: sum([]byte("weights"))}}}
	if err := extractTar(&b, a, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "escape")); err == nil {
		t.Fatal("a file left the directory")
	}
}

// flaky drops every transfer after step bytes and serves ranges.
type flaky struct {
	body []byte
	step int
}

func (f flaky) RoundTrip(r *http.Request) (*http.Response, error) {
	var from int
	status := http.StatusOK
	header := http.Header{}
	if v := r.Header.Get("Range"); v != "" {
		_, _ = fmt.Sscanf(v, "bytes=%d-", &from)
		status = http.StatusPartialContent
		header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(f.body)-1, len(f.body)))
	}
	part := f.body[from:min(from+f.step, len(f.body))]
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(part)), Request: r}, nil
}

func TestInterruptedDownloadGoesOn(t *testing.T) {
	body := []byte("0123456789abcdefghij")
	pin := videoengine.Pin{URL: "https://github.com/x", SHA256: sum(body), Size: int64(len(body))}
	var got bytes.Buffer
	if err := download(context.Background(), &http.Client{Transport: flaky{body, 8}}, pin, &got); err != nil || got.String() != string(body) {
		t.Fatalf("%q %v", got.String(), err)
	}
	pin.SHA256 = sum([]byte("other"))
	if err := download(context.Background(), &http.Client{Transport: flaky{body, 12}}, pin, io.Discard); err == nil {
		t.Fatal("a resumed download passed with another digest")
	}
}

// A server that answers a request for the rest with the whole does not leave the installation stuck on the kept part, and the pin
// still decides.
func TestAKeptPartBeginsAgainWithoutRanges(t *testing.T) {
	const url = "https://github.com/a/model.onnx"
	body := []byte("0123456789abcdefghij")
	for name, sent := range map[string][]byte{"the pinned file": body, "another file": []byte("0123456789abcdefghiX")} {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, partPrefix+sum(body)), body[:8], 0o600); err != nil {
			t.Fatal(err)
		}
		a := videoengine.Archive{URL: url, SHA256: sum(body), Size: int64(len(body)), Kind: KindFile, Members: []videoengine.Member{{To: "m", SHA256: sum(body)}}}
		dir, err := Install(context.Background(), Set{root, "v", "t", "test", []videoengine.Archive{a}}, &http.Client{Transport: served{url: sent}}, nil)
		if !bytes.Equal(sent, body) {
			if !errors.Is(err, errDigest) {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if got, readErr := os.ReadFile(filepath.Join(dir, "m")); err != nil || readErr != nil || !bytes.Equal(got, body) {
			t.Errorf("%s: %q %v %v", name, got, err, readErr)
		}
	}
}

// stalled answers the first request with half of the body and then silence on an open connection.
type stalled struct {
	body  []byte
	calls *int
}

type silence struct {
	left io.Reader
	ctx  context.Context
}

func (s silence) Read(p []byte) (int, error) {
	if n, _ := s.left.Read(p); n > 0 {
		return n, nil
	}
	<-s.ctx.Done()
	return 0, s.ctx.Err()
}

func (silence) Close() error { return nil }

func (s stalled) RoundTrip(r *http.Request) (*http.Response, error) {
	*s.calls++
	half := len(s.body) / 2
	if *s.calls == 1 {
		return &http.Response{StatusCode: http.StatusOK, Body: silence{bytes.NewReader(s.body[:half]), r.Context()}}, nil
	}
	head := http.Header{"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", half, len(s.body)-1, len(s.body))}}
	return &http.Response{StatusCode: http.StatusPartialContent, Header: head, Body: io.NopCloser(bytes.NewReader(s.body[half:]))}, nil
}

func TestSilentDownloadIsCutAndGoesOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		body, calls, began := []byte("0123456789abcdefghij"), 0, time.Now()
		pin := videoengine.Pin{URL: "https://github.com/x", SHA256: sum(body), Size: int64(len(body))}
		var got bytes.Buffer
		if err := download(t.Context(), &http.Client{Transport: stalled{body, &calls}}, pin, &got); err != nil || got.String() != string(body) || calls != 2 {
			t.Fatalf("%q %v after %d requests", got.String(), err, calls)
		}
		if waited := time.Since(began); waited > 2*downloadIdle {
			t.Fatalf("the silence was waited for %s", waited)
		}
	})
}

func TestDownloadsOnlyFromAllowedHosts(t *testing.T) {
	for _, u := range []string{"http://github.com/x", "https://evil.example/x", "https://u@github.com/x", "https://github.com:8443/x"} {
		req, err := http.NewRequest(http.MethodGet, u, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		if allowedDownload(req.URL) == nil {
			t.Errorf("%s is allowed", u)
		}
		if Client().CheckRedirect(req, nil) == nil {
			t.Errorf("a redirect to %s is allowed", u)
		}
	}
	for _, target := range Targets() {
		archives, ok := Pins(target)
		if !ok {
			t.Fatalf("%s has no pins", target)
		}
		seen := map[string]bool{}
		for _, a := range archives {
			req, _ := http.NewRequest(http.MethodGet, a.URL, http.NoBody)
			if err := allowedDownload(req.URL); err != nil || len(a.SHA256) != 64 || a.Size <= 0 {
				t.Errorf("%s: %s: bad pin %v", target, a.URL, err)
			}
			for _, m := range a.Members {
				if len(m.SHA256) != 64 || seen[m.To] {
					t.Errorf("%s: %s: bad member", target, m.To)
				}
				seen[m.To] = true
			}
		}
		for _, p := range []string{browserPath} {
			if !seen[p] {
				t.Errorf("%s: no %s", target, p)
			}
		}
	}
}

func TestChangedProgramIsNeverHandedOut(t *testing.T) {
	tools := Toolset{Dir: t.TempDir(), Target: "darwin-arm64"}
	if _, err := tools.Browser(); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("missing: %v", err)
	}
	p := filepath.Join(tools.Dir, browserPath)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("another program"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := tools.Browser(); !errors.Is(err, ErrTampered) {
		t.Fatalf("changed: %v", err)
	}
	m := videoengine.Member{To: "x", SHA256: sum([]byte("y"))}
	link := filepath.Join(tools.Dir, "link")
	target := filepath.Join(tools.Dir, "target")
	_ = os.WriteFile(target, []byte("y"), 0o600)
	_ = os.Symlink(target, link)
	if err := checkFile(link, m); !errors.Is(err, ErrTampered) {
		t.Fatalf("link: %v", err)
	}
	_ = os.Chmod(target, 0o666)
	if err := checkFile(target, m); !errors.Is(err, ErrTampered) {
		t.Fatalf("writable by others: %v", err)
	}
}

// appZip is a zip of files and links, as a macOS application bundle has them.
func appZip(t *testing.T, files, links map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, set := range []map[string]string{files, links} {
		for name, content := range set {
			h := &zip.FileHeader{Name: name}
			h.SetMode(0o755)
			if _, link := links[name]; link {
				h.SetMode(fs.ModeSymlink | 0o755)
			}
			f, err := w.CreateHeader(h)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = f.Write([]byte(content))
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestBundleLinksStayInside(t *testing.T) {
	const url = "https://storage.googleapis.com/b/app.zip"
	files := map[string]string{"d/F/Versions/1/lib": "code"}
	try := func(kind string, links map[string]string) (string, error) {
		body := appZip(t, files, links)
		a := videoengine.Archive{
			URL: url, SHA256: sum(body), Size: int64(len(body)), Kind: kind,
			Trees: []videoengine.Tree{{From: "d", To: "browser"}},
		}
		root := t.TempDir()
		return Install(context.Background(), Set{root, "v", "t", "test", []videoengine.Archive{a}},
			&http.Client{Transport: served{url: body}}, nil)
	}
	good := map[string]string{"d/F/Versions/Current": "1", "d/F/lib": "Versions/Current/lib"}
	dir, err := try(KindApp, good)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "browser", "F", "lib")); err != nil || string(got) != "code" {
		t.Fatalf("the linked file: %q %v", got, err)
	}
	if st, err := os.Stat(filepath.Join(dir, "browser", "F", "lib")); err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("an executable of a bundle lost its bit: %v %v", st, err)
	}
	if _, err := try(KindZip, good); err == nil {
		t.Error("a plain archive made links")
	}
	for name, links := range map[string]map[string]string{
		"absolute":            {"d/F/x": "/etc/hosts"},
		"leaving the tree":    {"d/F/x": "../../../../x"},
		"to nothing":          {"d/F/x": "Versions/2/lib"},
		"under another link":  {"d/F/Versions/Current": "1", "d/F/Versions/Current/x": "lib"},
		"out through a chain": {"d/F/a": "..", "d/F/b": "a/.."},
	} {
		if _, err := try(KindApp, links); err == nil {
			t.Errorf("%s: installed", name)
		}
	}
}
