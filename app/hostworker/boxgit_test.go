//go:build unix

package hostworker

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// gitIn runs git in dir and fails the test when it does not succeed.
func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// repoWithBox makes a repository with one commit and a worktree of it, and returns both resolved paths and a place for the view.
func repoWithBox(t *testing.T) (repo, box, view string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, box, view = filepath.Join(root, "repo"), filepath.Join(root, "boxes", "box-1"), filepath.Join(root, "turn", "gitview")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-q", "-m", "first commit")
	gitIn(t, repo, "worktree", "add", "-q", "-b", "box/one", box)
	return repo, box, view
}

// gitWithView runs git in the box with the environment of the view and nothing of the user's configuration.
func gitWithView(t *testing.T, box string, view boxGitView, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = box
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null"}, view.Env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestBoxGitViewLetsGitReadTheBox: git with the environment of the view reads the status, the history and the changes of the
// box; the view holds a configuration of the computer's own and nothing of the owner's; an ordinary repository and a plain
// folder get no view.
func TestBoxGitViewLetsGitReadTheBox(t *testing.T) {
	repo, box, viewDir := repoWithBox(t)
	gitIn(t, repo, "remote", "add", "origin", "https://user:secret-value@example.invalid/x.git")
	gitIn(t, repo, "config", "http.https://example.invalid/.extraheader", "AUTHORIZATION: basic abc")
	gitIn(t, repo, "config", "sendemail.smtpPass", "another-secret")
	if err := os.WriteFile(filepath.Join(box, "a.txt"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	view, closed := buildBoxGitView(box, viewDir)
	if closed != "" {
		t.Fatalf("the view was not made: %s", closed)
	}
	for _, args := range [][]string{{"status", "--short"}, {"log", "--oneline", "-1"}, {"diff", "--stat"}, {"branch", "--show-current"}} {
		out, err := gitWithView(t, box, view, args...)
		if err != nil {
			t.Fatalf("git %v with the view: %v\n%s", args, err, out)
		}
		want := map[string]string{"status": " M a.txt", "log": "first commit", "diff": "a.txt", "branch": "box/one"}[args[0]]
		if !strings.Contains(out, want) {
			t.Fatalf("git %v = %q, want %q in it", args, out, want)
		}
	}
	config, err := os.ReadFile(filepath.Join(viewDir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"secret-value", "another-secret", "basic abc", "example.invalid", "remote", "sendemail"} {
		if strings.Contains(string(config), secret) {
			t.Fatalf("the configuration of the view holds %q:\n%s", secret, config)
		}
	}
	gitDirOfRepo := filepath.Join(repo, ".git")
	for _, path := range view.Reads {
		if path == gitDirOfRepo || path == filepath.Join(gitDirOfRepo, "config") || strings.HasPrefix(path, filepath.Join(gitDirOfRepo, "logs")) || strings.HasPrefix(path, filepath.Join(gitDirOfRepo, "modules")) {
			t.Fatalf("the view opens %q", path)
		}
	}
	worktree := filepath.Join(gitDirOfRepo, "worktrees", "box-1")
	want := []string{viewDir, filepath.Join(worktree, "HEAD"), filepath.Join(worktree, "index"), filepath.Join(worktree, "commondir"), filepath.Join(worktree, "gitdir"), filepath.Join(gitDirOfRepo, "objects"), filepath.Join(gitDirOfRepo, "refs")}
	if !slices.Equal(view.Reads, want) {
		t.Fatalf("the view opens %v, want exactly %v", view.Reads, want)
	}
	if _, closed := buildBoxGitView(repo, viewDir); closed != boxGitNotWorktree {
		t.Fatalf("an ordinary repository got a view (%q)", closed)
	}
	if _, closed := buildBoxGitView(t.TempDir(), viewDir); closed != boxGitNotWorktree {
		t.Fatalf("a plain folder got a view (%q)", closed)
	}
}

// TestBoxGitViewStaysClosed covers what keeps the repository closed.
func TestBoxGitViewStaysClosed(t *testing.T) {
	t.Run("a pointer into a repository that keeps a record for a path inside this folder", func(t *testing.T) {
		// Round 7, F1: another repository B registered a worktree at <box>/nested; the agent links nested to the box itself and
		// rewrites the `.git` file of the box to name the record of B. The record of B names <box>/nested/.git, not <box>/.git.
		_, box, viewDir := repoWithBox(t)
		other, _, _ := repoWithBox(t)
		gitIn(t, other, "worktree", "add", "-q", "-b", "nested", filepath.Join(box, "nested"))
		if err := os.RemoveAll(filepath.Join(box, "nested")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(".", filepath.Join(box, "nested")); err != nil {
			t.Fatal(err)
		}
		pointer := "gitdir: " + filepath.Join(other, ".git", "worktrees", "nested") + "\n"
		if err := os.WriteFile(filepath.Join(box, ".git"), []byte(pointer), 0o600); err != nil {
			t.Fatal(err)
		}
		if view, closed := buildBoxGitView(box, viewDir); closed != boxGitNotWorktree || len(view.Reads) != 0 {
			t.Fatalf("the rewritten pointer opened %v (%q)", view.Reads, closed)
		}
	})
	t.Run("a pointer that is a symbolic link", func(t *testing.T) {
		_, box, viewDir := repoWithBox(t)
		_, otherBox, _ := repoWithBox(t)
		if err := os.Remove(filepath.Join(box, ".git")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(otherBox, ".git"), filepath.Join(box, ".git")); err != nil {
			t.Fatal(err)
		}
		if _, closed := buildBoxGitView(box, viewDir); closed != boxGitNotWorktree {
			t.Fatalf("a linked pointer made a view (%q)", closed)
		}
	})
	t.Run("a pointer that is a FIFO does not hold the turn", func(t *testing.T) {
		_, box, viewDir := repoWithBox(t)
		if err := os.Remove(filepath.Join(box, ".git")); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(filepath.Join(box, ".git"), 0o600); err != nil {
			t.Skip("no FIFO here")
		}
		if _, closed := buildBoxGitView(box, viewDir); closed != boxGitNotWorktree {
			t.Fatalf("a FIFO made a view (%q)", closed)
		}
	})
	t.Run("objects that name another store", func(t *testing.T) {
		for _, name := range []string{"alternates", "http-alternates"} {
			repo, box, viewDir := repoWithBox(t)
			if err := os.WriteFile(filepath.Join(repo, ".git", "objects", "info", name), []byte("https://user:secret@example.invalid/objects\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if view, closed := buildBoxGitView(box, viewDir); closed != boxGitUnsupported || len(view.Reads) != 0 {
				t.Fatalf("a repository with %s made a view (%q)", name, closed)
			}
		}
	})
	t.Run("a split index", func(t *testing.T) {
		_, box, viewDir := repoWithBox(t)
		gitIn(t, box, "update-index", "--split-index")
		if view, closed := buildBoxGitView(box, viewDir); closed != boxGitUnsupported || len(view.Reads) != 0 {
			t.Fatalf("a worktree with a split index made a view (%q)", closed)
		}
	})
	t.Run("an extension the view does not carry", func(t *testing.T) {
		repo, box, viewDir := repoWithBox(t)
		gitIn(t, repo, "config", "extensions.worktreeConfig", "true")
		if _, closed := buildBoxGitView(box, viewDir); closed != boxGitUnsupported {
			t.Fatalf("a repository with an extension made a view (%q)", closed)
		}
	})
}

// TestBoxViewConfigCarriesTheShortListOnly reads configurations as text: only the listed keys come through, whatever else
// the owner keeps there, and a line of [core] or [extensions] that cannot be read plainly closes the view.
func TestBoxViewConfigCarriesTheShortListOnly(t *testing.T) {
	got, ok := boxViewConfig("[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = false\n\teditor = \"vim -u secret\"\n\tsshCommand = ssh -i /keys/id\n[remote \"origin\"]\n\turl = https://user:sec\\\nret@example.invalid/repo\n[include]\n\tpath = auth.inc\n[credential]\n\thelper = store --file=/x\n# extraheader is deliberately unused\n")
	if !ok || got != "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tfilemode = true\n" {
		t.Fatalf("config = %q, %v", got, ok)
	}
	if got, ok := boxViewConfig("[core]\n\trepositoryformatversion = 1\n[extensions]\n\tobjectFormat = sha256\n"); !ok || !strings.Contains(got, "objectformat = sha256") || !strings.Contains(got, "repositoryformatversion = 1") {
		t.Fatalf("sha256 config = %q, %v", got, ok)
	}
	for name, text := range map[string]string{
		"a quoted value of a carried key": "[core]\n\tautocrlf = \"true\"\n",
		"a comment after a carried key":   "[core]\n\tfilemode = false # comment\n",
		"a carried key without a value":   "[core]\n\tfilemode\n",
		"an unknown extension":            "[extensions]\n\trefStorage = reftable\n",
		"a continued line in core":        "[core]\n\teditor = a \\\n\trepositoryformatversion = 0\n",
		"a bad format version":            "[core]\n\trepositoryformatversion = 7\n",
		"a section with a key inline":     "[core] bare = false\n",
	} {
		if got, ok := boxViewConfig(text); ok {
			t.Fatalf("%s gave a configuration: %q", name, got)
		}
	}
}

// TestBoxGitViewKeepsTheBoundaryOfAShallowHistory: the view of a shallow repository carries its boundary, so the history ends
// at the boundary instead of failing on a commit the repository does not have (round 8, F8).
func TestBoxGitViewKeepsTheBoundaryOfAShallowHistory(t *testing.T) {
	source, _, _ := repoWithBox(t)
	if err := os.WriteFile(filepath.Join(source, "b.txt"), []byte("b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, source, "add", "-A")
	gitIn(t, source, "commit", "-q", "-m", "second commit")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	shallow, box, viewDir := filepath.Join(root, "shallow"), filepath.Join(root, "box"), filepath.Join(root, "turn", "gitview")
	gitIn(t, root, "clone", "-q", "--depth", "1", "file://"+source, shallow)
	gitIn(t, shallow, "worktree", "add", "-q", "-b", "box/one", box)
	if _, err := os.Stat(filepath.Join(shallow, ".git", "shallow")); err != nil {
		t.Skip("this git made no shallow clone")
	}
	// The clone recorded where it fetched from in the main checkout only; the worktree of the box has no fetch record.
	view, closed := buildBoxGitView(box, viewDir)
	if closed != "" {
		t.Fatalf("the view of a shallow repository was not made: %s", closed)
	}
	out, err := gitWithView(t, box, view, "log", "--oneline")
	if err != nil || !strings.Contains(out, "second commit") || strings.Contains(out, "first commit") {
		t.Fatalf("git log in a shallow box: %v\n%s", err, out)
	}
}
