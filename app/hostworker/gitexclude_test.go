package hostworker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitOut runs git in dir with no configuration of the user and returns its output; the test fails on an error.
func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
}

func writeFiles(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAWriteTurnKeepsTheServiceFilesOutOfGit (IMPL-072, live check of 17 November, defect 3): the turn of a work with the write
// mode in a folder that is a repository adds the patterns of the service files to the local exclude file of the clone, once, so
// git status shows the files of the project only; the .gitignore of the owner is not written.
func TestAWriteTurnKeepsTheServiceFilesOutOfGit(t *testing.T) {
	needGit(t)
	f := newWorkFixture(t)
	gitOut(t, f.folder, "init", "-q")
	writeFiles(t, f.folder, "main.py", ".breans-task-passport.json", ".breans-task-lock", ".breans-work.json", ".breans/work-1.md")
	for range 2 {
		ws, pin, code := f.run(t)
		if code != "" || ws == nil {
			t.Fatalf("the turn did not start: %q", code)
		}
		pin.Close()
	}
	if got := strings.TrimSpace(gitOut(t, f.folder, "status", "--porcelain")); got != "?? main.py" {
		t.Fatalf("git status shows %q", got)
	}
	raw, err := os.ReadFile(filepath.Join(f.folder, ".git", "info", "exclude"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range serviceExcludes() {
		if n := strings.Count(string(raw), "\n"+line+"\n"); n != 1 {
			t.Fatalf("the exclude file holds %q %d times:\n%s", line, n, raw)
		}
	}
	if _, err := os.Stat(filepath.Join(f.folder, ".gitignore")); !os.IsNotExist(err) {
		t.Fatalf("the .gitignore of the project was written: %v", err)
	}
}

// TestAWorktreeIsLeftAlone (review of the live fixes of IMPL-072, P1): in a worktree .git is a file the agents can write and the
// common directory it names is not known to the host from its own records, so nothing is written and the turn is not failed; a .git
// file that points nowhere is left alone as well.
func TestAWorktreeIsLeftAlone(t *testing.T) {
	needGit(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, tree := worktreeOf(t, root, "repo")
	before := excludeText(t, filepath.Join(repo, ".git"))
	if err := excludeServiceFiles(tree); err != nil {
		t.Fatal(err)
	}
	if got := excludeText(t, filepath.Join(repo, ".git")); got != before {
		t.Fatalf("the exclude file of the repository of a worktree was written:\n%s", got)
	}
	broken := filepath.Join(root, "broken")
	writeFiles(t, broken, ".git")
	if err := excludeServiceFiles(broken); err != nil {
		t.Fatalf("a .git file without a pointer failed the turn: %v", err)
	}
}

// worktreeOf makes a repository with a worktree under root and returns the paths of the repository and of the worktree.
func worktreeOf(t *testing.T, root, name string) (repo, tree string) {
	t.Helper()
	repo, tree = filepath.Join(root, name), filepath.Join(root, name+"-tree")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	gitOut(t, repo, "init", "-q")
	gitOut(t, repo, "commit", "-q", "--allow-empty", "-m", "first")
	gitOut(t, repo, "worktree", "add", "-q", tree)
	return repo, tree
}

// excludeText returns the exclude file of the git directory, empty when there is none.
func excludeText(t *testing.T, gitDir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(gitDir, "info", "exclude"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}

// TestAForgedGitPointerWritesNoOtherRepository (review of the live fixes of IMPL-072, P1): the .git file of a work folder is
// written by its agents, so a pointer that names the record of another worktree, a relative path or "..", or a record whose
// commondir leads to another repository, opens nothing: the exclude file of no other repository is written and the turn is
// not failed.
func TestAForgedGitPointerWritesNoOtherRepository(t *testing.T) {
	needGit(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	victim, victimTree := worktreeOf(t, root, "victim")
	other, _ := worktreeOf(t, root, "other")
	record := filepath.Join(victim, ".git", "worktrees", filepath.Base(victimTree))
	beforeVictim, beforeOther := excludeText(t, filepath.Join(victim, ".git")), excludeText(t, filepath.Join(other, ".git"))

	folder := filepath.Join(root, "folder")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(folder, record)
	if err != nil {
		t.Fatal(err)
	}
	pointers := map[string]string{
		"the record of another folder": record,
		"a relative path":              rel,
		"a path with ..":               filepath.Join(root, "folder") + "/../victim/.git/worktrees/" + filepath.Base(victimTree),
	}
	for name, gitdir := range pointers {
		if err := os.WriteFile(filepath.Join(folder, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := excludeServiceFiles(folder); err != nil {
			t.Fatalf("%s failed the turn: %v", name, err)
		}
	}

	// A record that points back at the folder but whose commondir names another repository.
	forged := filepath.Join(victim, ".git", "worktrees", "forged")
	if err := os.MkdirAll(forged, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range [][2]string{{"gitdir", filepath.Join(folder, ".git") + "\n"}, {"commondir", filepath.Join(other, ".git") + "\n"}} {
		if err := os.WriteFile(filepath.Join(forged, f[0]), []byte(f[1]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(folder, ".git"), []byte("gitdir: "+forged+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := excludeServiceFiles(folder); err != nil {
		t.Fatal(err)
	}
	if got := excludeText(t, filepath.Join(victim, ".git")); got != beforeVictim {
		t.Fatalf("the exclude file of the repository of another worktree was written:\n%s", got)
	}
	if got := excludeText(t, filepath.Join(other, ".git")); got != beforeOther {
		t.Fatalf("the exclude file of another repository was written:\n%s", got)
	}
}

// TestALinkInTheGitDirectoryLeadsNowhere (review of the live fixes of IMPL-072, P1): a link in place of .git/info, or of the
// exclude file, does not carry the write out of the info directory of the folder's own repository.
func TestALinkInTheGitDirectoryLeadsNowhere(t *testing.T) {
	needGit(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(outside, "exclude")
	if err := os.WriteFile(target, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	linkedInfo := filepath.Join(root, "linked-info")
	if err := os.Mkdir(linkedInfo, 0o700); err != nil {
		t.Fatal(err)
	}
	gitOut(t, linkedInfo, "init", "-q")
	info := filepath.Join(linkedInfo, ".git", "info")
	if err := os.RemoveAll(info); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, info); err != nil {
		t.Fatal(err)
	}
	if err := excludeServiceFiles(linkedInfo); err != nil {
		t.Fatalf("a linked info directory failed the turn: %v", err)
	}

	linkedFile := filepath.Join(root, "linked-file")
	if err := os.Mkdir(linkedFile, 0o700); err != nil {
		t.Fatal(err)
	}
	gitOut(t, linkedFile, "init", "-q")
	exclude := filepath.Join(linkedFile, ".git", "info", "exclude")
	if err := os.Remove(exclude); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(exclude), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, exclude); err != nil {
		t.Fatal(err)
	}
	if err := excludeServiceFiles(linkedFile); err != nil {
		t.Fatalf("a linked exclude file failed the turn: %v", err)
	}

	if raw, err := os.ReadFile(target); err != nil || string(raw) != "keep\n" {
		t.Fatalf("the file outside the repository was written: %q %v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "info")); !os.IsNotExist(err) {
		t.Fatalf("a directory was made outside the repository: %v", err)
	}
}

// TestTheExcludeLinesAreAddedOnce: the lines of the host are appended after a line of the owner that lacks its line break, and a
// file that holds them already gets nothing more.
func TestTheExcludeLinesAreAddedOnce(t *testing.T) {
	if got := missingExcludes("# own"); got != "\n.breans/\n.breans-*\n" {
		t.Fatalf("appended %q", got)
	}
	if got := missingExcludes(".breans/\r\n.breans-*\r\n"); got != "" {
		t.Fatalf("appended %q to a file that holds the lines", got)
	}
	if got := missingExcludes(""); got != ".breans/\n.breans-*\n" {
		t.Fatalf("appended %q to an empty file", got)
	}
}

// TestASwapBetweenStepsLeadsNowhere (review of the live fixes of IMPL-072, P1): an agent that puts a link in place of the folder, of
// its .git or of .git/info between two steps of the host does not carry the write out of the folder: the host reaches each next
// directory through the one it holds open, and refuses a link.
func TestASwapBetweenStepsLeadsNowhere(t *testing.T) {
	needGit(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "other")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	gitOut(t, other, "init", "-q")
	otherGit := filepath.Join(other, ".git")
	before := excludeText(t, otherGit)
	swap := func(path, target string) {
		t.Helper()
		if err := os.Rename(path, path+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name, at string
		swap     func(folder string)
		// written is the exclude file the host writes, as a suffix of the path of the folder; empty when none is.
		written string
	}{
		{"the folder after it was opened", "folder", func(folder string) { swap(folder, other) }, ".moved/.git/info/exclude"},
		{".git before it is opened", "folder", func(folder string) { swap(filepath.Join(folder, ".git"), otherGit) }, ""},
		{"info after .git was opened", "git", func(folder string) {
			if err := os.MkdirAll(filepath.Join(folder, ".git", "info"), 0o755); err != nil {
				t.Fatal(err)
			}
			swap(filepath.Join(folder, ".git", "info"), filepath.Join(otherGit, "info"))
		}, ""},
		{"info after it was opened", "info", func(folder string) {
			swap(filepath.Join(folder, ".git", "info"), filepath.Join(otherGit, "info"))
		}, "/.git/info.moved/exclude"},
	}
	for i, c := range cases {
		folder := filepath.Join(root, fmt.Sprintf("folder%d", i))
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		gitOut(t, folder, "init", "-q")
		err := excludeServiceFilesStep(folder, func(step string) {
			if step == c.at {
				c.swap(folder)
			}
		})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := excludeText(t, otherGit); got != before {
			t.Fatalf("%s: the exclude file of another repository was written:\n%s", c.name, got)
		}
		if c.written == "" {
			continue
		}
		if got, err := os.ReadFile(folder + c.written); err != nil || !strings.Contains(string(got), ".breans-*\n") {
			t.Fatalf("%s: the folder's own exclude file holds %q (%v)", c.name, got, err)
		}
	}
}
