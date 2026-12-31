package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestCodexHandsNPMBindsTheActualProgram(t *testing.T) {
	platform := runtime.GOOS + "-" + runtime.GOARCH
	target := personalupdate.CodexVendorTarget(platform)
	if target == "" {
		t.Skip("unsupported personal computer platform")
	}
	suffix := strings.Replace(platform, "amd64", "x64", 1)
	for _, layout := range []string{"nested", "hoisted"} {
		t.Run(layout, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			put := func(path, body string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			parent := filepath.Join(dir, "node_modules", "@openai", "codex")
			wrapper := filepath.Join(parent, "bin", "codex.js")
			put(wrapper, "#!/bin/sh\nexit 1\n")
			put(filepath.Join(parent, "package.json"), `{"name":"@openai/codex","version":"0.180.0"}`)
			base := filepath.Dir(parent)
			if layout == "nested" {
				base = filepath.Join(parent, "node_modules", "@openai")
			}
			pkg := filepath.Join(base, "codex-"+suffix)
			put(filepath.Join(pkg, "package.json"), `{"name":"@openai/codex","version":"0.180.0-`+suffix+`"}`)
			tree := filepath.Join(pkg, "vendor", target)
			marker := filepath.Join(tree, codexPackageFile)
			put(marker, `{"version":"0.180.0"}`)
			native := filepath.Join(tree, "bin", "codex")
			put(native, "#!/bin/sh\nprintf 'codex-cli 0.180.0'\n")
			probe := handsProbe{bins: systemCLIs{codex: wrapper}}
			lookup := func() (string, error) {
				inventory, proof, err := probe.resolve("codex", providerlogins.Login{}, false)
				if err == nil && (inventory.Path != wrapper || proof.Path != native || inventory.Digest == proof.Digest || proof.Digest == "") {
					t.Fatalf("inventory=%+v proof=%+v", inventory, proof)
				}
				return proof.Digest, err
			}
			digest, err := lookup()
			if err != nil {
				t.Fatal(err)
			}
			if !codexPackageMatches(native, "0.180.0") || codexPackageMatches(native, "0.179.0") {
				t.Fatal("package did not require the exact runtime release")
			}
			put(native, "#!/bin/sh\nexit 2\n")
			if changed, err := lookup(); err != nil || changed == digest {
				t.Fatalf("proof survived binary replacement: %s %v", changed, err)
			}
			entry, program, err := probe.resolve("codex", providerlogins.Login{}, false)
			if err != nil {
				t.Fatal(err)
			}
			probe.passed = map[handsProbeKey]handsProbeResult{handsKey("codex", program.Digest): handsPassed}
			probe.announced = make(map[string]handsAnnouncement)
			caps := ports.Capabilities{BinaryDigest: entry.Digest, CLIVersion: "0.180.0"}
			probe.observe("codex", caps)
			if !probe.ready("codex", entry.Digest) {
				t.Fatal("proved installation not announced")
			}
			put(marker, `{"version":"0.179.0"}`)
			probe.observe("codex", caps)
			if probe.ready("codex", entry.Digest) {
				t.Fatal("the unchanged wrapper kept an invalid proof")
			}
			if _, err := lookup(); !errors.Is(err, errCodexPackage) {
				t.Fatalf("mismatched release: %v", err)
			}
			put(marker, `{"version":"0.180.0"}`)
			if err := os.Remove(native); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(wrapper, native); err != nil {
				t.Fatal(err)
			}
			if _, err := lookup(); !errors.Is(err, errCodexPackage) {
				t.Fatalf("redirected executable: %v", err)
			}
		})
	}
}

// TestHostCodexHandsInstalledCLI exercises the production launcher, including the private executable snapshot.
func TestHostCodexHandsInstalledCLI(t *testing.T) {
	path := os.Getenv("BREANS_CODEX_HANDS_PROOF_BIN")
	if path == "" {
		t.Skip("set BREANS_CODEX_HANDS_PROOF_BIN to exercise the installed CLI")
	}
	probe := handsProbe{ctx: t.Context(), bins: systemCLIs{codex: path}, env: []string{"PATH=" + os.Getenv("PATH")}}
	_, bin, err := probe.resolve("codex", providerlogins.Login{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := probe.prove(t.Context(), "codex", bin); err != nil {
		t.Fatal(err)
	}
}
