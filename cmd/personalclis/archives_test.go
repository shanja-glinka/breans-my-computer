package main

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/testsupport/inmemoryhttp"
)

// The archives of the list are saved under the name of their SHA-512; an archive already in place is not downloaded again, a
// platform filter limits the set, and an archive whose bytes do not match the list is refused and leaves no file.
func TestSaveArchivesNamesFilesBySHA512AndKeepsWhatIsThere(t *testing.T) {
	archives := map[string][]byte{"darwin-arm64": []byte("archive one"), "linux-amd64": []byte("archive two")}
	var mu sync.Mutex
	var asked []string
	server := inmemoryhttp.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		name := strings.TrimSuffix(filepath.Base(r.URL.Path), ".tgz")
		body, ok := archives[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	defer server.Close()
	client := &http.Client{Transport: metadataTransport{server: server}}

	list := personalupdate.CLIManifest{Schema: 1, CLI: map[string]personalupdate.CLISpec{}}
	digest := func(b []byte) (integrity, hexed string) {
		sum := sha512.Sum512(b)
		return "sha512-" + base64.StdEncoding.EncodeToString(sum[:]), hex.EncodeToString(sum[:])
	}
	triples := map[string]string{"darwin-arm64": "aarch64-apple-darwin", "darwin-amd64": "x86_64-apple-darwin", "linux-amd64": "x86_64-unknown-linux-musl", "linux-arm64": "aarch64-unknown-linux-musl"}
	for _, executor := range []string{clisupport.Claude, clisupport.Codex} {
		spec := personalupdate.CLISpec{Version: clisupport.Install(executor), Targets: map[string]personalupdate.CLITarget{}}
		for _, platform := range []string{"darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64"} {
			body, ok := archives[platform]
			if !ok {
				body = archives["linux-amd64"]
			}
			integrity, _ := digest(body)
			key := platform
			if !ok {
				key = "linux-amd64"
			}
			bin := "package/claude"
			if executor == clisupport.Codex {
				bin = "package/vendor/" + triples[platform] + "/bin/codex"
			}
			spec.Targets[platform] = personalupdate.CLITarget{
				Package: "@fixture/" + executor + "-" + platform, Version: spec.Version, Bin: bin,
				Tarball: "https://registry.npmjs.org/fixture/-/" + key + ".tgz", Integrity: integrity,
			}
		}
		list.CLI[executor] = spec
	}
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	listPath := filepath.Join(t.TempDir(), "cli.json")
	if err := os.WriteFile(listPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "cli")

	if err := saveArchives(context.Background(), client, listPath, dir, "darwin-arm64", io.Discard); err != nil {
		t.Fatal(err)
	}
	_, want := digest(archives["darwin-arm64"])
	got, err := os.ReadFile(filepath.Join(dir, want+".tgz"))
	if err != nil || !bytes.Equal(got, archives["darwin-arm64"]) {
		t.Fatalf("the archive is not under its SHA-512 name: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("other files appeared: %v", entries)
	}
	if len(asked) != 1 {
		t.Fatalf("requests: %q", asked)
	}

	// A second run finds the archive and asks for nothing; "all" adds the second archive only.
	if err := saveArchives(context.Background(), client, listPath, dir, "all", io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 {
		t.Fatalf("requests after the second run: %q", asked)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Fatalf("files: %v", entries)
	}

	// A damaged file under the right name is replaced; an archive that does not match the list is refused and leaves nothing.
	if err := os.WriteFile(filepath.Join(dir, want+".tgz"), []byte("damaged"), 0o644); err != nil {
		t.Fatal(err)
	}
	archives["darwin-arm64"] = []byte("tampered at the registry")
	err = saveArchives(context.Background(), client, listPath, dir, "darwin-arm64", io.Discard)
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("a tampered archive was accepted: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".archive-") {
			t.Fatalf("a temporary file stayed: %s", e.Name())
		}
	}
}
