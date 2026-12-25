package worknote

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestTheNotesOfAFolderStayOutOfItsCommits (live check of 17 November, defect 3): the note of a work in a folder that is no repository lies in
// <folder>/.breans. When the agents make the folder a repository and commit all of it, the note is not committed, and the .gitignore of the
// project is not touched.
func TestTheNotesOfAFolderStayOutOfItsCommits(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	folder := t.TempDir()
	ctx := context.Background()
	if err := New(fakeGit{}, nil).Write(ctx, folder, idA, note(t, idA, time.Now(), "", "")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "main.py"), []byte("print(1)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, gitBin, args...)
		cmd.Dir = folder
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("init", "-q")
	run("add", "-A")
	staged := run("diff", "--cached", "--name-only")
	if strings.Contains(staged, FolderDirName) || !strings.Contains(staged, "main.py") {
		t.Fatalf("git add -A staged %q", staged)
	}
	if _, err := os.Stat(filepath.Join(folder, ".gitignore")); !os.IsNotExist(err) {
		t.Fatalf("the .gitignore of the project was written: %v", err)
	}
}

// TestALegacyDirectoryOfNotesIsKeptOutOfGit: a folder that became a repository after its notes were written keeps them in its tree; the next
// note goes into the git directory, and the old directory is kept out of git as well. A file the owner put there is left as it is.
func TestALegacyDirectoryOfNotesIsKeptOutOfGit(t *testing.T) {
	n, folder, _ := repoNotes(t, fakeGit{})
	legacy := filepath.Join(folder, FolderDirName)
	if err := os.Mkdir(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := n.Write(context.Background(), folder, idA, note(t, idA, time.Now(), "", "")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(legacy, IgnoreFile)); err != nil || string(got) != ignoreText {
		t.Fatalf("the old directory is not kept out of git: %q %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(legacy, IgnoreFile), []byte("own\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := n.Write(context.Background(), folder, idA, note(t, idA, time.Now(), "", "")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(legacy, IgnoreFile)); string(got) != "own\n" {
		t.Fatalf("the file of the owner was replaced: %q", got)
	}
}
