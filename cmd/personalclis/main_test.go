package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/testsupport/inmemoryhttp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport/clisupporttest"
)

// fakeRegistry is the version list of the fake registry (D-172 item 2) around the versions of the product: the newest stable
// version of each range, the versions a build must skip (prereleases, Codex's per-platform versions, a deprecated one,
// another major version, one below the range) and a newer Codex whose native packages are not published yet.
type fakeRegistry struct {
	versions map[string][]string
	// claude and codex are the versions a build must pick.
	claude, codex, deprecated string
	// complete are the Codex versions whose native packages exist in the fake registry.
	complete map[string]bool
}

func newFakeRegistry() fakeRegistry {
	claudeMin, codexMin := clisupport.Minimum(clisupport.Claude), clisupport.Minimum(clisupport.Codex)
	claude, codex := clisupporttest.NextMinor(claudeMin), clisupporttest.NextMinor(codexMin)
	deprecated := clisupporttest.NextPatch(codex)
	unfinished := clisupporttest.NextMinor(codex)
	return fakeRegistry{
		versions: map[string][]string{
			"@anthropic-ai/claude-code": {
				clisupporttest.Below(claudeMin), claudeMin, claude, clisupporttest.NextMinor(claude) + "-beta.1",
				clisupporttest.NextMajor(claudeMin),
			},
			"@openai/codex": {
				clisupporttest.Below(codexMin), codexMin, codexMin + "-darwin-arm64", codex, deprecated, unfinished,
				unfinished + "-alpha.1", clisupporttest.NextMajor(codexMin),
			},
		},
		claude: claude, codex: codex, deprecated: deprecated,
		complete: map[string]bool{codexMin: true, codex: true, deprecated: true},
	}
}

func TestLookupResolvesExactNativeAliasesAndRequiresIntegrity(t *testing.T) {
	registry := newFakeRegistry()
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete metadata", true: "missing integrity fails"}[missing], func(t *testing.T) {
			archives := map[string][]byte{}
			for target, triple := range map[string]string{"darwin-arm64": "aarch64-apple-darwin", "darwin-x64": "x86_64-apple-darwin", "linux-x64": "x86_64-unknown-linux-musl", "linux-arm64": "aarch64-unknown-linux-musl"} {
				var b bytes.Buffer
				z := gzip.NewWriter(&b)
				w := tar.NewWriter(z)
				if err := w.WriteHeader(&tar.Header{Name: "package/vendor/" + triple + "/bin/codex", Mode: 0o755, Size: 1}); err != nil {
					t.Fatal(err)
				}
				if _, err := w.Write([]byte("x")); err != nil {
					t.Fatal(err)
				}
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				if err := z.Close(); err != nil {
					t.Fatal(err)
				}
				archives[target] = b.Bytes()
			}
			server := inmemoryhttp.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, ".tgz") {
					_, _ = w.Write(archives[strings.TrimSuffix(filepath.Base(r.URL.Path), ".tgz")])
					return
				}
				parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
				if len(parts) == 2 {
					if !strings.Contains(r.Header.Get("Accept"), "npm.install-v1") {
						http.Error(w, "the abbreviated version list is expected", http.StatusBadRequest)
						return
					}
					pkg := strings.Join(parts, "/")
					versions := map[string]map[string]string{}
					for _, v := range registry.versions[pkg] {
						versions[v] = map[string]string{}
					}
					versions[registry.deprecated] = map[string]string{"deprecated": "withdrawn"}
					_ = json.NewEncoder(w).Encode(map[string]any{"name": pkg, "versions": versions})
					return
				}
				if len(parts) != 3 {
					http.Error(w, "bad metadata path", http.StatusBadRequest)
					return
				}
				pkg, version := strings.Join(parts[:2], "/"), parts[2]
				meta := map[string]any{"name": pkg, "version": version}
				// The newest Codex is published without native packages: its metadata has no optionalDependencies.
				if pkg == "@anthropic-ai/claude-code" || (pkg == "@openai/codex" && registry.complete[version]) {
					deps := map[string]string{}
					for _, target := range []string{"darwin-arm64", "darwin-x64", "linux-x64", "linux-arm64"} {
						ref := version
						if pkg == "@openai/codex" {
							ref = "npm:@openai/codex@" + version + "-" + target
						}
						deps[pkg+"-"+target] = ref
					}
					meta["optionalDependencies"] = deps
				} else {
					_, target, _ := strings.Cut(version, "-")
					hash := sha512.Sum512(archives[target])
					integrity := "sha512-" + base64.StdEncoding.EncodeToString(hash[:])
					if missing {
						integrity = ""
					}
					meta["dist"] = map[string]string{"tarball": "https://registry.npmjs.org/native/-/" + target + ".tgz", "integrity": integrity}
				}
				_ = json.NewEncoder(w).Encode(meta)
			}))
			defer server.Close()
			client := &http.Client{Transport: metadataTransport{server: server}}
			m, err := resolve(context.Background(), client)
			if missing {
				if err == nil {
					t.Fatal("lookup accepted missing integrity")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			_, err = personalupdate.ParseCLIManifest(raw)
			if (err != nil) != missing {
				t.Fatalf("metadata validation: %v, missing=%v", err, missing)
			}
			if !missing {
				// D-172 item 2: the newest stable version of the range, skipping the deprecated and the unfinished ones,
				// prereleases and other major versions.
				if m.CLI["codex"].Version != registry.codex || m.CLI["claude"].Version != registry.claude {
					t.Fatalf("picked claude %q codex %q, want %s and %s", m.CLI["claude"].Version, m.CLI["codex"].Version, registry.claude, registry.codex)
				}
				c := m.CLI["codex"].Targets["darwin-arm64"]
				if c.Package != "@openai/codex" || c.Version != registry.codex+"-darwin-arm64" || c.Bin != "package/vendor/aarch64-apple-darwin/bin/codex" {
					t.Fatalf("npm alias lost: %+v", c)
				}
				file := filepath.Join(t.TempDir(), "cli.json")
				if err := os.WriteFile(file, raw, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := run(context.Background(), file, io.Discard); err != nil {
					t.Fatalf("-check refused discovered bin: %v", err)
				}
				c.Bin = "package/vendor/aarch64-apple-darwin/codex/codex"
				m.CLI["codex"].Targets["darwin-arm64"] = c
				bad, err := json.Marshal(m)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, bad, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := run(context.Background(), file, io.Discard); err == nil {
					t.Fatal("-check accepted obsolete Codex layout")
				}
			}
		})
	}
}

type metadataTransport struct{ server *httptest.Server }

func (r metadataTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	u := *req.URL
	clone.URL = &u
	u.Scheme = "http"
	u.Host = strings.TrimPrefix(r.server.URL, "http://")
	return r.server.Client().Transport.RoundTrip(clone)
}

// TestNoStableVersionInTheRangeFails pins that a registry with nothing inside the range stops the build: a version out
// of range is never silently picked.
func TestNoStableVersionInTheRangeFails(t *testing.T) {
	server := inmemoryhttp.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"name": strings.TrimPrefix(r.URL.Path, "/"), "versions": map[string]any{"0.100.0": map[string]string{}, "1.0.0": map[string]string{}, "2.1.326-rc.1": map[string]string{}}})
	}))
	defer server.Close()
	client := &http.Client{Transport: metadataTransport{server: server}}
	if _, err := resolve(context.Background(), client); err == nil || !strings.Contains(err.Error(), "no stable version") {
		t.Fatalf("resolve with nothing in range: %v", err)
	}
}
