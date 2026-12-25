package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/testsupport/inmemoryhttp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func cliPackage(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for name, content := range map[string]string{
		"package/package.json": `{"name":"@anthropic-ai/claude-code-darwin-arm64"}`,
		"package/claude":       "#!/bin/sh\nprintf '%s\\n' '" + clisupport.Install(clisupport.Claude) + "'\n",
	} {
		if err := w.WriteHeader(&tar.Header{Name: name, Size: int64(len(content)), Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// cliFixtureVersion is the version a fixture release lists for an executor; tests set it to show that any version of the supported range installs.
var cliFixtureVersion = clisupport.Install

func cliRelease(t *testing.T, integrity string) (personalupdate.Layout, personalrelease.KeySet, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keys := personalrelease.KeySet{{N: 1, Pub: pub}}
	l := personalupdate.Layout{Home: t.TempDir()}
	feed := t.TempDir()
	m := personalrelease.Manifest{Release: "0123456789ab", Serial: 1}
	list := personalupdate.CLIManifest{Schema: 1, CLI: map[string]personalupdate.CLISpec{}}
	for _, executor := range []string{clisupport.Claude, clisupport.Codex} {
		s := personalupdate.CLISpec{Version: cliFixtureVersion(executor), Targets: map[string]personalupdate.CLITarget{}}
		for _, target := range []string{"darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64"} {
			native := personalupdate.CLITarget{
				Package: "@fixture/" + executor + "-" + target,
				Version: s.Version, Tarball: "https://registry.npmjs.org/fixture/-/cli.tgz", Integrity: integrity, Bin: "package/claude",
			}
			if executor == clisupport.Codex {
				triple := map[string]string{"darwin-arm64": "aarch64-apple-darwin", "darwin-amd64": "x86_64-apple-darwin", "linux-amd64": "x86_64-unknown-linux-musl", "linux-arm64": "aarch64-unknown-linux-musl"}[target]
				native.Bin = "package/vendor/" + triple + "/bin/codex"
			}
			s.Targets[target] = native
		}
		list.CLI[executor] = s
	}
	data, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string][]byte{
		"cli": data, "hostworker-" + runtime.GOOS + "-" + runtime.GOARCH: []byte("worker"),
		"hostpair-" + runtime.GOOS + "-" + runtime.GOARCH: []byte("pair"), "breans.sh": []byte("script"), "shim.sh": []byte("shim"),
	}
	for base, body := range payload {
		h := sha256.Sum256(body)
		digest := hex.EncodeToString(h[:])
		name, err := personalrelease.FinalName(base, digest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(feed, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
		m.Files = append(m.Files, personalrelease.File{Name: name, SHA256: digest, Size: int64(len(body))})
	}
	raw, err := personalrelease.EncodeManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{"release.json": raw, "release.json.sig": personalrelease.EncodeSignature(ed25519.Sign(priv, raw))} {
		if err := os.WriteFile(filepath.Join(feed, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := (personalupdate.Installer{Layout: l, Builtin: keys}).Execute(context.Background(), feed); err != nil {
		t.Fatal(err)
	}
	return l, keys, "0123456789ab-1"
}

// localRegistryTransport sends production-shaped registry requests only to the task-owned local httptest server.
type localRegistryTransport struct {
	origin *url.URL
	base   http.RoundTripper
}

func (r localRegistryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	copyReq := req.Clone(req.Context())
	copyURL := *copyReq.URL
	copyReq.URL = &copyURL
	copyReq.URL.Scheme, copyReq.URL.Host = r.origin.Scheme, r.origin.Host
	return r.base.RoundTrip(copyReq)
}

func TestCLICopyFromSignedReleaseThroughLocalRegistry(t *testing.T) {
	archive := cliPackage(t)
	hash := sha512.Sum512(archive)
	good := "sha512-" + base64.StdEncoding.EncodeToString(hash[:])
	server := inmemoryhttp.New(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	defer server.Close()
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: time.Second, Transport: localRegistryTransport{origin: origin, base: server.Client().Transport}}
	for _, bad := range []bool{false, true} {
		name := "verified package installs and runs"
		integrity := good
		if bad {
			name, integrity = "wrong integrity installs nothing and keeps PATH", "sha512-"+base64.StdEncoding.EncodeToString(make([]byte, sha512.Size))
		}
		t.Run(name, func(t *testing.T) {
			l, keys, version := cliRelease(t, integrity)
			installer := personalupdate.CLIInstaller{Layout: l, Builtin: keys, Download: registryDownload(client)}
			r := installer.Execute(context.Background(), version, clisupport.Claude)
			cfg := config.HostWorkerConfig{PersonalKeyRoot: "personal", ClaudeBin: "claude", CodexBin: "codex"}
			selectCLICopy(&cfg, r)
			if bad {
				if r.Path != "" || r.Status.Managed || cfg.ClaudeBin != "claude" || !strings.Contains(r.Status.Reason, "Контрольная сумма") || !strings.Contains(r.Status.Reason, personalupdate.CLIManualCommand(clisupport.Claude)) {
					t.Fatalf("unsafe selection: %+v, cfg=%+v", r, cfg)
				}
				entries, err := os.ReadDir(filepath.Join(l.Home, "cli", "claude"))
				if err != nil || len(entries) != 0 {
					t.Fatalf("failed install left downloads or executable: %v, %v", entries, err)
				}
				return
			}
			if !r.Status.Managed || r.Status.Reason != "" || cfg.ClaudeBin != r.Path || r.Status.Version != clisupport.Install(clisupport.Claude) {
				t.Fatalf("copy not selected: %+v", r)
			}
			out, err := exec.CommandContext(context.Background(), r.Path, "--version").Output()
			if err != nil || strings.TrimSpace(string(out)) != clisupport.Install(clisupport.Claude) {
				t.Fatalf("verified executable: %q, %v", out, err)
			}
			t.Logf("verified copy --version: %s", strings.TrimSpace(string(out)))
			installer.Download = func(context.Context, string) (io.ReadCloser, error) {
				t.Fatal("retained copy downloaded again")
				return nil, nil
			}
			if again := installer.Execute(context.Background(), version, clisupport.Claude); again.Path != r.Path {
				t.Fatalf("retained copy refused: %+v", again)
			}
			if err := os.Remove(r.Path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("/bin/sh", r.Path); err != nil {
				t.Fatal(err)
			}
			if linked := installer.Execute(context.Background(), version, clisupport.Claude); linked.Path != "" || linked.Status.Managed {
				t.Fatalf("linked retained copy accepted: %+v", linked)
			}
			if err := os.Remove(r.Path); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(r.Path, []byte("corrupt"), 0o755); err != nil {
				t.Fatal(err)
			}
			if broken := installer.Execute(context.Background(), version, clisupport.Claude); broken.Path != "" || broken.Status.Managed {
				t.Fatalf("corrupt retained copy accepted: %+v", broken)
			}
		})
	}
}

// TestCodexTreeKeepsAndVerifiesNativeResources mirrors the real native package: 43 regular files and no links.
func TestCodexTreeKeepsAndVerifiesNativeResources(t *testing.T) {
	triple := map[string]string{"darwin-arm64": "aarch64-apple-darwin", "darwin-amd64": "x86_64-apple-darwin", "linux-amd64": "x86_64-unknown-linux-musl", "linux-arm64": "aarch64-unknown-linux-musl"}[runtime.GOOS+"-"+runtime.GOARCH]
	files := map[string]string{
		"bin/codex":          "#!/bin/sh\nif [ \"$1\" = --version ]; then printf '%s\\n' '" + clisupport.Install("codex") + "'; else exec \"${0%/bin/codex}/codex-path/rg\"; fi\n",
		"codex-path/rg":      "#!/bin/sh\nprintf '%s\\n' bundled-rg\n",
		"codex-package.json": `{"name":"@openai/codex"}`,
	}
	for n := range 40 {
		files[fmt.Sprintf("codex-resources/nested/resource-%02d.json", n)] = fmt.Sprintf(`{"resource":%d}`, n)
	}
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for name, data := range files {
		mode := int64(0o644)
		if strings.HasPrefix(name, "bin/") || strings.HasPrefix(name, "codex-path/") {
			mode = 0o755
		}
		if err := w.WriteHeader(&tar.Header{Name: "package/vendor/" + triple + "/" + name, Typeflag: tar.TypeReg, Size: int64(len(data)), Mode: mode}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	archive := b.Bytes()
	h := sha512.Sum512(archive)
	l, keys, version := cliRelease(t, "sha512-"+base64.StdEncoding.EncodeToString(h[:]))
	server := inmemoryhttp.New(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	installer := personalupdate.CLIInstaller{Layout: l, Builtin: keys, Download: registryDownload(&http.Client{Transport: localRegistryTransport{origin: origin, base: server.Client().Transport}})}
	r := installer.Execute(context.Background(), version, "codex")
	dir := filepath.Join(l.Home, "cli", "codex", clisupport.Install("codex"))
	if !r.Status.Managed || r.Path != filepath.Join(dir, "bin", "codex") {
		t.Fatalf("native tree not selected: %+v", r)
	}
	for _, arg := range []string{"--version", "--fixture-resource"} {
		want := clisupport.Install("codex")
		if arg != "--version" {
			want = "bundled-rg"
		}
		out, err := exec.CommandContext(context.Background(), r.Path, arg).Output()
		if err != nil || strings.TrimSpace(string(out)) != want {
			t.Fatalf("native executable %s: %q, %v", arg, out, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "receipt.json"))
	if err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		Files map[string]struct {
			SHA256 string `json:"sha256"`
		} `json:"files"`
	}
	if err := json.Unmarshal(raw, &receipt); err != nil {
		t.Fatal(err)
	}
	if len(receipt.Files) != 43 {
		t.Fatalf("receipt has %d files, want 43", len(receipt.Files))
	}
	for name, data := range files {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		sum := sha256.Sum256([]byte(data))
		if err != nil || string(got) != data || receipt.Files[name].SHA256 != hex.EncodeToString(sum[:]) {
			t.Fatalf("lost file/hash %s: %v", name, err)
		}
	}
	installer.Download = func(context.Context, string) (io.ReadCloser, error) {
		t.Fatal("retained tree downloaded again")
		return nil, nil
	}
	if again := installer.Execute(context.Background(), version, "codex"); again.Path != r.Path {
		t.Fatalf("retained tree refused: %+v", again)
	}
	if err := os.WriteFile(filepath.Join(dir, "codex-resources", "nested", "resource-00.json"), []byte("corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if broken := installer.Execute(context.Background(), version, "codex"); broken.Status.Managed || broken.Path != "" {
		t.Fatalf("corrupt resource accepted: %+v", broken)
	}
}

func TestCLICopyDoesNotDownloadBeforeReleaseAndMetadataVerify(t *testing.T) {
	h := sha512.Sum512(cliPackage(t))
	for _, name := range []string{"cli.json", "release.json.sig"} {
		t.Run(name, func(t *testing.T) {
			l, keys, version := cliRelease(t, "sha512-"+base64.StdEncoding.EncodeToString(h[:]))
			if err := os.WriteFile(filepath.Join(l.Home, "versions", version, name), []byte("tampered"), 0o755); err != nil {
				t.Fatal(err)
			}
			i := personalupdate.CLIInstaller{Layout: l, Builtin: keys, Download: func(context.Context, string) (io.ReadCloser, error) {
				t.Fatal("unverified release reached the download")
				return nil, nil
			}}
			if r := i.Execute(context.Background(), version, "claude"); r.Path != "" || r.Status.Managed || r.Status.Reason == "" {
				t.Fatalf("tampering did not preserve fallback: %+v", r)
			}
		})
	}
}

func TestCLICopyRefusesLinkedAndWritableDirectories(t *testing.T) {
	h := sha512.Sum512(cliPackage(t))
	for _, linked := range []bool{false, true} {
		t.Run(map[bool]string{true: "linked directory", false: "writable directory"}[linked], func(t *testing.T) {
			l, keys, version := cliRelease(t, "sha512-"+base64.StdEncoding.EncodeToString(h[:]))
			dir := filepath.Join(l.Home, "cli")
			var err error
			if linked {
				err = os.Symlink(t.TempDir(), dir)
			} else {
				err = os.Mkdir(dir, 0o700)
				if err == nil {
					err = os.Chmod(dir, 0o777)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			i := personalupdate.CLIInstaller{Layout: l, Builtin: keys, Download: func(context.Context, string) (io.ReadCloser, error) {
				t.Fatal("unsafe destination reached download")
				return nil, nil
			}}
			if r := i.Execute(context.Background(), version, "claude"); r.Path != "" || r.Status.Managed || r.Status.Reason == "" {
				t.Fatalf("unsafe destination accepted: %+v", r)
			}
		})
	}
}

func TestCLICopyRecoversMetadataSkippedByLegacyUpdaterOnlyWhenSignedBytesMatch(t *testing.T) {
	archive := cliPackage(t)
	h := sha512.Sum512(archive)
	for _, corrupt := range []bool{false, true} {
		t.Run(map[bool]string{false: "signed embedded payload", true: "untrusted embedded payload"}[corrupt], func(t *testing.T) {
			l, keys, version := cliRelease(t, "sha512-"+base64.StdEncoding.EncodeToString(h[:]))
			file := filepath.Join(l.Home, "versions", version, "cli.json")
			embedded, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if corrupt {
				embedded = append(embedded, 'x')
			}
			i := personalupdate.CLIInstaller{
				Layout: l, Builtin: keys, EmbeddedMetadata: embedded,
				Download: func(context.Context, string) (io.ReadCloser, error) {
					if corrupt {
						t.Fatal("unsigned metadata reached the download")
					}
					return io.NopCloser(bytes.NewReader(archive)), nil
				},
			}
			r := i.Execute(context.Background(), version, "claude")
			if r.Status.Managed == corrupt || (r.Path != "") == corrupt {
				t.Fatalf("legacy recovery: %+v", r)
			}
		})
	}
}

func TestRegistryDownloadRefusesOtherOriginsAndRedirects(t *testing.T) {
	var targetCalls int
	server := inmemoryhttp.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			targetCalls++
		}
		http.Redirect(w, r, "http://outside.invalid/target", http.StatusFound)
	}))
	defer server.Close()
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	download := registryDownload(&http.Client{Transport: localRegistryTransport{origin: origin, base: server.Client().Transport}})
	for _, raw := range []string{"http://registry.npmjs.org/a.tgz", "https://registry.npmjs.org.evil/a.tgz", "https://registry.npmjs.org:443/a.tgz", "https://user@registry.npmjs.org/a.tgz", "https://registry.npmjs.org/a.tgz"} {
		if body, err := download(context.Background(), raw); err == nil {
			_ = body.Close()
			t.Errorf("accepted origin or redirect: %s", raw)
		}
	}
	if targetCalls != 0 {
		t.Fatal("followed registry redirect")
	}
}

func TestCLICopySelectionPreservesSharedHostsAndReportsPersonalFallback(t *testing.T) {
	for _, personal := range []bool{false, true} {
		cfg := config.HostWorkerConfig{ClaudeBin: "owner-claude", CodexBin: "owner-codex"}
		if personal {
			cfg.PersonalKeyRoot = "personal"
		}
		selectCLICopy(&cfg, personalupdate.CLIResult{Path: "/managed/claude", Status: clisupport.CopyStatus{Executor: "claude", Managed: true}})
		if (cfg.ClaudeBin == "/managed/claude") != personal || cfg.CodexBin != "owner-codex" {
			t.Fatalf("wrong runtime selection: %+v", cfg)
		}
	}
	copies := []clisupport.CopyStatus{{Executor: "claude", Version: clisupport.Install("claude"), Reason: "Используется PATH"}}
	since := time.Now()
	p := programWithCLI(func() *ports.ProgramStatus { return &ports.ProgramStatus{State: "disabled", Since: since} }, copies)()
	if p.State != "disabled" || !p.Since.Equal(since) || len(p.CLI) != 1 || p.CLI[0].Reason != copies[0].Reason {
		t.Fatalf("lost program or CLI status: %+v", p)
	}
}

func TestPersonalClaudeWorkProfileDoesNotArmManagedReplacement(t *testing.T) {
	const profile = "/owner/bin/claude-work"
	cfg := config.HostWorkerConfig{PersonalKeyRoot: "personal", PersonalExecutor: "claude", ClaudeBin: profile}
	prepared := preparePersonalCLIs(t.Context(), &cfg, &personalupdate.Layout{Home: t.TempDir()}, "test-release", slog.Default())
	if cfg.ClaudeBin != profile || len(prepared.Installs) != 0 {
		t.Fatalf("explicit profile was changed or an install was queued: path=%q, installs=%d", cfg.ClaudeBin, len(prepared.Installs))
	}
	const reason = "Выбран профиль claude-work."
	copies := prepared.Book.snapshot()
	if !clisupport.ValidCopies(copies) || len(copies) != 1 || copies[0].Managed || copies[0].Reason != reason {
		t.Fatalf("profile decision was not reported: %+v", copies)
	}
}

// TestManagedCopyIsThatVersionOfTheSignedListWhichTheRangeHolds pins D-172 item 2: the installer takes the version from the signed
// list, whatever stable version of the supported range the release build resolved, and reports exactly it; the report is valid.
func TestManagedCopyIsThatVersionOfTheSignedListWhichTheRangeHolds(t *testing.T) {
	archive := cliPackage(t)
	hash := sha512.Sum512(archive)
	server := inmemoryhttp.New(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	defer server.Close()
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: time.Second, Transport: localRegistryTransport{origin: origin, base: server.Client().Transport}}
	newer := "2.2.7"
	prev := cliFixtureVersion
	cliFixtureVersion = func(executor string) string {
		if executor == clisupport.Claude {
			return newer
		}
		return prev(executor)
	}
	t.Cleanup(func() { cliFixtureVersion = prev })
	l, keys, version := cliRelease(t, "sha512-"+base64.StdEncoding.EncodeToString(hash[:]))
	r := personalupdate.CLIInstaller{Layout: l, Builtin: keys, Download: registryDownload(client)}.Execute(context.Background(), version, clisupport.Claude)
	if !r.Status.Managed || r.Status.Version != newer || !clisupport.ValidCopies([]clisupport.CopyStatus{r.Status}) ||
		r.Path != filepath.Join(l.Home, "cli", "claude", newer, "claude") {
		t.Fatalf("the newer version of the range was not installed as listed: %+v", r)
	}
}
