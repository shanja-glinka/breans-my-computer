package personalfeed

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

func TestForeignRedirectIsRefusedAndSameOriginRedirectFollowed(t *testing.T) {
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("foreign")) }))
	t.Cleanup(foreign.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/personal/release.json":
			http.Redirect(w, r, foreign.URL+"/release.json", http.StatusFound)
		case "/personal/keys/2.json":
			http.Redirect(w, r, "/personal/missing.json", http.StatusFound)
		case "/personal/missing.json":
			http.NotFound(w, r)
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	t.Cleanup(origin.Close)
	src, err := New(origin.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := src.Open(ctx, "release.json"); err == nil {
		t.Fatal("a redirect to a foreign origin was followed")
	}
	if _, err := src.Open(ctx, "keys/2.json"); !errors.Is(err, personalupdate.ErrNotFound) {
		t.Fatalf("same-origin redirect ending in 404: got %v, want ErrNotFound", err)
	}
	if _, err := src.Open(ctx, "../secret"); !errors.Is(err, personalupdate.ErrPayload) {
		t.Fatalf("an unsafe name: %v, want ErrPayload", err)
	}
}

func TestNoCookieIsSentBack(t *testing.T) {
	var mu sync.Mutex
	sent := 0
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			mu.Lock()
			sent++
			mu.Unlock()
		}
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "1"})
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(origin.Close)
	src, err := New(origin.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.json", "b.json"} {
		rc, err := src.Open(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(rc)
		_ = rc.Close()
	}
	mu.Lock()
	defer mu.Unlock()
	if sent != 0 {
		t.Fatalf("%d requests carried a cookie", sent)
	}
}

func TestPlainHTTPToAPublicHostIsRefused(t *testing.T) {
	if _, err := New("http://threads.example", nil); err == nil {
		t.Fatal("plain http to a public host was accepted")
	}
}

// TestUpdaterReadsASignedFeedOverHTTP runs one update check through this transport against a signed feed.
func TestUpdaterReadsASignedFeedOverHTTP(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	const label = "0123456789ab"
	m := personalrelease.Manifest{Release: label, Serial: 3}
	goos, goarch := runtime.GOOS, runtime.GOARCH
	for _, base := range []string{"hostworker-" + goos + "-" + goarch, "hostpair-" + goos + "-" + goarch} {
		content := []byte("payload " + base + "\n")
		sum := sha256.Sum256(content)
		name, err := personalrelease.FinalName(base, hex.EncodeToString(sum[:]))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, name, content)
		m.Files = append(m.Files, personalrelease.File{Name: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(content))})
	}
	for _, plain := range []string{"breans.sh", "shim.sh"} {
		content := []byte("payload " + plain + "\n")
		sum := sha256.Sum256(content)
		writeFile(t, dir, plain, content)
		m.Files = append(m.Files, personalrelease.File{Name: plain, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(content))})
	}
	raw, err := personalrelease.EncodeManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "release.json", raw)
	writeFile(t, dir, "release.json.sig", personalrelease.EncodeSignature(ed25519.Sign(priv, raw)))

	origin := httptest.NewServer(http.StripPrefix("/personal/", http.FileServer(http.Dir(dir))))
	t.Cleanup(origin.Close)
	layout := personalupdate.Layout{Home: t.TempDir()}
	if err := layout.Prepare(); err != nil {
		t.Fatal(err)
	}
	if err := layout.State().SetOrigin(origin.URL); err != nil {
		t.Fatal(err)
	}
	updater := personalupdate.Updater{
		Layout:  layout,
		Builtin: personalrelease.KeySet{{N: 1, Pub: pub}},
		Feed: func(o string) (personalupdate.Source, error) {
			s, err := New(o, nil)
			if err != nil {
				return nil, err
			}
			return s, nil
		},
	}
	out, err := updater.Execute(context.Background(), true)
	if err != nil || out.Kind != personalupdate.OutcomeSwitched {
		t.Fatalf("update over HTTP: %+v, %v; want switched", out, err)
	}
	if _, err := os.Stat(filepath.Join(layout.Version(label, 3), "hostworker")); err != nil {
		t.Fatalf("the staged program is missing: %v", err)
	}
}

// writeFile stores one file of the test feed.
func writeFile(t *testing.T, dir, name string, content []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
		t.Fatal(err)
	}
}
