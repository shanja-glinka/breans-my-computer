package codexcatalogfile_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/codexcatalogfile"
)

const catalog = `{"models":[{"slug":"luna","display_name":"Luna","supported_reasoning_levels":[],"shell_type":"shell_command","visibility":"list","supported_in_api":true,"priority":0,"support_verbosity":false,"truncation_policy":{"mode":"bytes","limit":10000},"experimental_supported_tools":[],"use_responses_lite":false,"model_messages":{"instructions_template":"public untouched metadata"},"unknown_future_field":{"preserved":true}}]}`

func TestCatalogExactCopyModesAndExclusiveOwnership(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	source := filepath.Join(home, "master.json")
	if err := os.WriteFile(source, []byte(catalog+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "private")
	file, err := codexcatalogfile.Copy(source, dir, "luna")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != catalog+"\n" {
		t.Fatal("catalog was projected, normalized, or truncated")
	}
	for path, mode := range map[string]os.FileMode{file: 0o600, dir: 0o700} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("private mode differs: %v", err)
		}
	}
	if _, err := codexcatalogfile.Copy(source, dir, "luna"); err == nil {
		t.Fatal("existing payload replaced")
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != catalog+"\n" {
		t.Fatal("collision altered existing payload")
	}
	if strings.Contains(codexcatalogfile.Setting(file), "untouched") {
		t.Fatal("metadata exposed in argv")
	}
}

func TestCatalogRefusesFallbackInvalidSchemaAndUnsafeSource(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"absent model", "empty model", "empty catalog", "null models", "slug only", "duplicate slug", "wrong flag type", "wrong truncation field", "malformed", "oversize", "public mode", "symlink", "hardlink", "directory", "fifo", "relative"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			source := filepath.Join(home, "master.json")
			data, model, mode := catalog, "luna", os.FileMode(0o600)
			switch name {
			case "absent model":
				model = "other"
			case "empty model":
				model = ""
			case "empty catalog":
				data = `{"models":[]}`
			case "null models":
				data = `{"models":null}`
			case "slug only":
				data = `{"models":[{"slug":"luna"}]}`
			case "duplicate slug":
				entry := strings.TrimSuffix(strings.TrimPrefix(catalog, `{"models":[`), `]}`)
				data = `{"models":[` + entry + "," + entry + `]}`
			case "wrong flag type":
				data = strings.ReplaceAll(catalog, `"use_responses_lite":false`, `"use_responses_lite":"false"`)
			case "wrong truncation field":
				data = strings.ReplaceAll(catalog, `"limit":10000`, `"length":10000`)
			case "malformed":
				data = "{"
			case "oversize":
				data = strings.Repeat("x", (4<<20)+1)
			case "public mode":
				mode = 0o644
			}
			if err := os.WriteFile(source, []byte(data), mode); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "symlink", "hardlink":
				link := filepath.Join(home, "link")
				var err error
				if name == "symlink" {
					err = os.Symlink(source, link)
				} else {
					err = os.Link(source, link)
				}
				if err != nil {
					t.Fatal(err)
				}
				source = link
			case "directory":
				source = home
			case "fifo":
				source = filepath.Join(home, "fifo")
				if err := syscall.Mkfifo(source, 0o600); err != nil {
					t.Fatal(err)
				}
			case "relative":
				source = "relative.json"
			}
			dir := filepath.Join(home, "private")
			if _, err := codexcatalogfile.Copy(source, dir, model); err == nil {
				t.Fatal("unsafe or fallback catalog accepted")
			}
			if _, err := os.Lstat(dir); !os.IsNotExist(err) {
				t.Fatal("refusal created private payload")
			}
		})
	}
}

// TestCatalogRegisteredMasterExactCopy checks the complete public master that
// the repository carries: its identity, and an exact private copy of it.
func TestCatalogRegisteredMasterExactCopy(t *testing.T) {
	t.Parallel()
	source, err := filepath.Abs("models-rust-v0.161.0.json")
	if err != nil {
		t.Fatal(err)
	}
	master, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(master)
	if len(master) != 423188 || hex.EncodeToString(digest[:]) != "a70fb24ef5853aec885c5db329b9b80d4dc8a6cd70dad74490cb184f2067705f" {
		t.Fatal("registered complete catalog bytes changed")
	}
	// The repository file is public (0644); Copy takes only a private master.
	private := filepath.Join(t.TempDir(), "master.json")
	if err := os.WriteFile(private, master, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := codexcatalogfile.Copy(private, filepath.Join(t.TempDir(), "private"), models.TestLuna)
	if err != nil {
		t.Fatalf("registered complete master rejected: %v", err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != string(master) {
		t.Fatal("private copy differs from the registered master")
	}
}
