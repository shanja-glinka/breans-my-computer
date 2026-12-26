package projectkit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

func TestProjectBriefUsesDeclaredNamesWithoutCommandsLinksOrSecrets(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	kit := standing(t.TempDir())
	putStackFile(t, folder, "package.json", `{"scripts":{"test":"echo private","prepare":"echo private","echo secret":"echo private","id_rsa":"private"}}`)
	putStackFile(t, folder, "Makefile", "test:\n\techo private\n")
	putStackFile(t, folder, "service/go.mod", "module fixture\n")
	putStackFile(t, folder, "service/a.go", "private")
	putStackFile(t, folder, "service/b.go", "private")
	putStackFile(t, folder, "service/deeper/nested.txt", "private")
	for _, hidden := range []string{"node_modules", "vendor", ".venv", ".git", "credentials-old.json", ".env", ".npmrc", "id_ed25519", "hidden.pem"} {
		putStackFile(t, folder, hidden+"/go.mod", "private")
	}
	putStackFile(t, folder, "service/auth.json", "private")
	other := t.TempDir()
	putStackFile(t, other, "package.json", `{"scripts":{"escape":"private"}}`)
	if err := os.Symlink(other, filepath.Join(folder, "external")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "package.json"), filepath.Join(folder, "service", "package.json")); err != nil {
		t.Fatal(err)
	}
	p, err := kit.InspectProject(t.Context(), folder)
	if err != nil || len(p.Parts) != 1 || p.Parts[0].Dir != "service" || p.Parts[0].Files != 3 ||
		!slices.Equal(p.Parts[0].Kinds, []string{"go", "mod"}) {
		t.Fatalf("parts: %+v, %v", p.Parts, err)
	}
	want := []workbridgev1.ProjectCheck{
		{Name: "test", From: "."},
		{Name: "make:test", From: "."},
		{Name: "build", From: "service"},
		{Name: "test", From: "service"},
		{Name: "vet", From: "service"},
	}
	if !slices.Equal(p.Checks, want) {
		t.Fatalf("checks: %+v", p.Checks)
	}
	raw, err := json.Marshal(p)
	if err != nil || strings.Contains(string(raw), "private") || strings.Contains(string(raw), folder) {
		t.Fatal("the brief exposed command text or a local path")
	}
}

func TestProjectBriefStopsAtTheSharedDirectoryBudget(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	for i := range workbridgev1.MaxProjectEntries + 1 {
		putStackFile(t, folder, fmt.Sprintf("part/file%d.go", i), "")
	}
	got, err := standing(t.TempDir()).InspectProject(t.Context(), folder)
	if err != nil || len(got.Parts) != 1 || got.Parts[0].Files < 1 || got.Parts[0].Files > workbridgev1.MaxProjectEntries-1 {
		t.Fatalf("partial inventory: %+v, %v", got.Parts, err)
	}
}

func TestProjectBriefRecognizesPythonTestsInsideTheInventory(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	putStackFile(t, folder, "pyproject.toml", "[project]")
	putStackFile(t, folder, "tests/test_shop.py", "")
	got, err := standing(t.TempDir()).InspectProject(t.Context(), folder)
	if err != nil || !slices.Contains(got.Checks, workbridgev1.ProjectCheck{Name: "test", From: "."}) {
		t.Fatalf("Python test discovery: %+v, %v", got.Checks, err)
	}
}
