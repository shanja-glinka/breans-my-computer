//go:build unix

package hostworker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBoxGitViewDoesNotOpenTheDirectoryOfNotes: the directory of the notes of works (IMPL-071 Z7) lies in the git directory of the repository
// of a box, and the view that the tools of a turn read opens neither it nor anything of it: the notes reach a turn only through the data layer.
func TestBoxGitViewDoesNotOpenTheDirectoryOfNotes(t *testing.T) {
	repo, box, viewDir := repoWithBox(t)
	notes := filepath.Join(repo, ".git", "breans")
	if err := os.MkdirAll(notes, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(notes, "work-00000000-0000-4000-8000-000000000001.md"), []byte("note\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	view, closed := buildBoxGitView(box, viewDir)
	if closed != "" {
		t.Fatalf("the view was not made: %s", closed)
	}
	for _, path := range view.Reads {
		if strings.HasPrefix(path, notes) {
			t.Fatalf("the view opens the directory of the notes: %q", path)
		}
	}
	if entries, err := os.ReadDir(viewDir); err != nil {
		t.Fatal(err)
	} else {
		for _, e := range entries {
			if e.Name() == "breans" {
				t.Fatal("the view carries the directory of the notes")
			}
		}
	}
}
