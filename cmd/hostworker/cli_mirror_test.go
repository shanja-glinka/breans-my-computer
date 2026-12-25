package main

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/testsupport/inmemoryhttp"
)

// source is a local HTTP server that records the path and Range header of every request.
type source struct {
	mu     sync.Mutex
	paths  []string
	ranges []string
	client *http.Client
}

func newSource(t *testing.T, serve func(n int, w http.ResponseWriter, r *http.Request)) *source {
	t.Helper()
	s := &source{}
	server := inmemoryhttp.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.ranges = append(s.ranges, r.Header.Get("Range"))
		n := len(s.paths)
		s.mu.Unlock()
		serve(n, w, r)
	}))
	t.Cleanup(server.Close)
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	s.client = &http.Client{Transport: localRegistryTransport{origin: origin, base: server.Client().Transport}}
	return s
}

func (s *source) requests() (paths, ranges []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...), append([]string(nil), s.ranges...)
}

func serveArchive(archive []byte) func(int, http.ResponseWriter, *http.Request) {
	return func(_ int, w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(archive))
	}
}

// mirrorFixture installs the signed package through a mirror and a registry that are separate local servers.
type mirrorFixture struct {
	archive   []byte
	hexDigest string
	installer personalupdate.CLIInstaller
	version   string
	dir       string
	mirror    *source
	registry  *source
	sources   []string
}

func newMirrorFixture(t *testing.T, serveMirror, serveRegistry func(*mirrorFixture) func(int, http.ResponseWriter, *http.Request)) *mirrorFixture {
	t.Helper()
	f := &mirrorFixture{archive: cliPackage(t)}
	sum := sha512.Sum512(f.archive)
	f.hexDigest = hex.EncodeToString(sum[:])
	f.mirror = newSource(t, serveMirror(f))
	f.registry = newSource(t, serveRegistry(f))
	l, keys, version := cliRelease(t, "sha512-"+base64.StdEncoding.EncodeToString(sum[:]))
	if err := l.State().SetOrigin("https://threads.example"); err != nil {
		t.Fatal(err)
	}
	f.version = version
	f.dir = filepath.Join(l.Home, "cli", clisupport.Claude)
	f.installer = personalupdate.CLIInstaller{
		Layout: l, Builtin: keys, DownloadFrom: registryDownloadFrom(f.registry.client), MirrorFrom: mirrorDownloadFrom(f.mirror.client),
		StallTimeout: 300 * time.Millisecond, Source: func(s string) { f.sources = append(f.sources, s) },
	}
	return f
}

func (f *mirrorFixture) install(t *testing.T) error {
	t.Helper()
	return f.installer.Install(context.Background(), f.version, clisupport.Claude)
}

func (f *mirrorFixture) parts(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".part") {
			out = append(out, e.Name())
		}
	}
	return out
}

func registryServes(f *mirrorFixture) func(int, http.ResponseWriter, *http.Request) {
	return func(n int, w http.ResponseWriter, r *http.Request) { serveArchive(f.archive)(n, w, r) }
}

// A mirror that has the archive serves it, at the address of the archive's SHA-512 on the origin the computer was installed from;
// the registry is not asked.
func TestCLIInstallTakesThePackageFromTheMirror(t *testing.T) {
	f := newMirrorFixture(t, func(f *mirrorFixture) func(int, http.ResponseWriter, *http.Request) { return serveArchive(f.archive) }, registryServes)
	if err := f.install(t); err != nil {
		t.Fatal(err)
	}
	paths, _ := f.mirror.requests()
	if len(paths) != 1 || paths[0] != "/personal/cli/"+f.hexDigest+".tgz" {
		t.Fatalf("mirror requests: %q", paths)
	}
	if p, _ := f.registry.requests(); len(p) != 0 {
		t.Fatalf("the registry was asked although the mirror served: %q", p)
	}
	if len(f.sources) != 1 || f.sources[0] != personalupdate.CLISourceMirror {
		t.Fatalf("sources: %q", f.sources)
	}
	if plan, err := f.installer.Plan(context.Background(), f.version, clisupport.Claude); err != nil || !plan.Installed {
		t.Fatalf("not installed: %+v, %v", plan, err)
	}
}

// A mirror without the file (404), a mirror that redirects and a mirror that fails to answer all leave the install to the registry.
func TestCLIInstallGoesToNPMWhenTheMirrorHasNoUsableFile(t *testing.T) {
	cases := map[string]func(int, http.ResponseWriter, *http.Request){
		"not found": func(_ int, w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) },
		"redirect": func(_ int, w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://outside.invalid/a.tgz", http.StatusFound)
		},
		"error": func(_ int, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) },
	}
	for name, serve := range cases {
		t.Run(name, func(t *testing.T) {
			f := newMirrorFixture(t, func(*mirrorFixture) func(int, http.ResponseWriter, *http.Request) { return serve }, registryServes)
			if err := f.install(t); err != nil {
				t.Fatalf("the registry did not take over: %v", err)
			}
			if p, _ := f.registry.requests(); len(p) != 1 {
				t.Fatalf("registry requests: %q", p)
			}
			if got := strings.Join(f.sources, ","); got != "mirror,npm" {
				t.Fatalf("sources: %q", got)
			}
			if left := f.parts(t); len(left) != 0 {
				t.Fatalf("partial downloads stayed: %v", left)
			}
		})
	}
}

// A mirror that serves bytes that do not match the signed SHA-512 is not trusted: its file is dropped and the registry is asked.
func TestCLIInstallRefusesACorruptMirrorAndUsesNPM(t *testing.T) {
	f := newMirrorFixture(t, func(*mirrorFixture) func(int, http.ResponseWriter, *http.Request) {
		return serveArchive([]byte("not the package"))
	}, registryServes)
	if err := f.install(t); err != nil {
		t.Fatalf("the registry did not take over: %v", err)
	}
	if p, _ := f.registry.requests(); len(p) != 1 {
		t.Fatalf("registry requests: %q", p)
	}
	if got := strings.Join(f.sources, ","); got != "mirror,npm" {
		t.Fatalf("sources: %q", got)
	}
	if left := f.parts(t); len(left) != 0 {
		t.Fatalf("the corrupt file was kept: %v", left)
	}
}

// A mirror that breaks after it delivered bytes keeps its part; the next attempt continues it from the same mirror with a Range
// request, and the registry is not asked at all.
func TestInterruptedMirrorDownloadResumesFromTheMirror(t *testing.T) {
	f := newMirrorFixture(t, func(f *mirrorFixture) func(int, http.ResponseWriter, *http.Request) {
		return func(n int, w http.ResponseWriter, r *http.Request) {
			if n == 1 {
				w.Header().Set("Content-Length", strconv.Itoa(len(f.archive)))
				_, _ = w.Write(f.archive[:len(f.archive)/2])
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}
			serveArchive(f.archive)(n, w, r)
		}
	}, registryServes)
	if err := f.install(t); err == nil {
		t.Fatal("the first attempt must be interrupted")
	}
	if parts := f.parts(t); len(parts) != 1 || !strings.HasSuffix(parts[0], "-mirror.part") {
		t.Fatalf("the part of the mirror was not kept apart: %v", parts)
	}
	if err := f.install(t); err != nil {
		t.Fatalf("the resumed download failed: %v", err)
	}
	_, ranges := f.mirror.requests()
	if len(ranges) != 2 || ranges[0] != "" || ranges[1] != "bytes="+strconv.Itoa(len(f.archive)/2)+"-" {
		t.Fatalf("mirror ranges: %q", ranges)
	}
	if p, _ := f.registry.requests(); len(p) != 0 {
		t.Fatalf("the registry was asked: %q", p)
	}
	if left := f.parts(t); len(left) != 0 {
		t.Fatalf("the finished download stayed: %v", left)
	}
}

// A part that one source left is never continued from the other: after the mirror breaks and then has no file, the registry
// starts from zero.
func TestPartOfOneSourceIsNotContinuedFromAnother(t *testing.T) {
	f := newMirrorFixture(t, func(f *mirrorFixture) func(int, http.ResponseWriter, *http.Request) {
		return func(n int, w http.ResponseWriter, r *http.Request) {
			if n == 1 {
				w.Header().Set("Content-Length", strconv.Itoa(len(f.archive)))
				_, _ = w.Write(f.archive[:len(f.archive)/2])
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}
			http.NotFound(w, r)
		}
	}, registryServes)
	_ = f.install(t)
	if err := f.install(t); err != nil {
		t.Fatalf("the registry did not take over: %v", err)
	}
	if _, ranges := f.registry.requests(); len(ranges) != 1 || ranges[0] != "" {
		t.Fatalf("the registry must start from zero: %q", ranges)
	}
	if left := f.parts(t); len(left) != 0 {
		t.Fatalf("partial downloads stayed: %v", left)
	}
}

// The mirror transport takes only an archive address of a feed origin: not a registry, a path outside the mirror, a query or a user.
func TestMirrorDownloadRefusesOtherAddresses(t *testing.T) {
	s := newSource(t, func(int, http.ResponseWriter, *http.Request) {})
	download := mirrorDownloadFrom(s.client)
	digest := strings.Repeat("a", 128)
	for _, raw := range []string{
		"https://registry.npmjs.org/a.tgz", "https://threads.example/personal/cli/abc.tgz", "https://threads.example/personal/" + digest + ".tgz",
		"https://threads.example/personal/cli/" + digest + ".tgz?x=1", "https://user@threads.example/personal/cli/" + digest + ".tgz",
		"http://threads.example/personal/cli/" + digest + ".tgz", "https://threads.example/personal/cli/../cli/" + digest + ".tgz",
	} {
		if part, err := download(context.Background(), raw, 0); err == nil {
			_ = part.Body.Close()
			t.Errorf("accepted %s", raw)
		}
	}
	if p, _ := s.requests(); len(p) != 0 {
		t.Fatalf("a refused address was requested: %q", p)
	}
	if part, err := download(context.Background(), "http://127.0.0.1:8080/personal/cli/"+digest+".tgz", 0); err == nil {
		_ = part.Body.Close()
	} else if strings.Contains(err.Error(), "not an archive address") {
		t.Fatalf("a loopback http origin of the development stand was refused: %v", err)
	}
}

// The manual one-time install (cli-copy) is built like the background one: after a break its second attempt asks for the rest
// (K2), not for the whole package.
func TestManualCLIInstallerContinuesAnInterruptedDownload(t *testing.T) {
	archive := cliPackage(t)
	sum := sha512.Sum512(archive)
	registry := newSource(t, func(n int, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(archive)))
			_, _ = w.Write(archive[:len(archive)/2])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		serveArchive(archive)(n, w, r)
	})
	l, keys, version := cliRelease(t, "sha512-"+base64.StdEncoding.EncodeToString(sum[:]))
	installer := newCLIInstaller(l, keys, registry.client)
	installer.StallTimeout = 300 * time.Millisecond
	if r := installer.Execute(context.Background(), version, clisupport.Claude); r.Path != "" {
		t.Fatalf("the interrupted attempt installed: %+v", r)
	}
	if r := installer.Execute(context.Background(), version, clisupport.Claude); r.Path == "" {
		t.Fatalf("the second attempt failed: %+v", r)
	}
	if _, ranges := registry.requests(); len(ranges) != 2 || ranges[1] != "bytes="+strconv.Itoa(len(archive)/2)+"-" {
		t.Fatalf("the second attempt did not ask for the rest: %q", ranges)
	}
}
