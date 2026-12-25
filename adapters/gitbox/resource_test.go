package gitbox_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// resourceRig makes a repository with a commit and a box on the branch box/x, on the real git program.
func resourceRig(t *testing.T) (g *gitbox.Git, repo, box string) {
	t.Helper()
	requireGit(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo = filepath.Join(root, "proj")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("node_modules/\n.env\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "init")
	g = gitbox.New([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_TERMINAL_PROMPT=0"})
	box = filepath.Join(root, ".breans-boxes", "proj-1")
	if err := os.MkdirAll(box, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := g.AddWorktree(t.Context(), repo, box, "box/x"); err != nil {
		t.Fatal(err)
	}
	return g, repo, box
}

func TestIdentifyBoxAndRepository(t *testing.T) {
	g, repo, box := resourceRig(t)
	b, err := g.Identify(t.Context(), box)
	if err != nil {
		t.Fatal(err)
	}
	r, err := g.Identify(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if b.Head != "refs/heads/box/x" || !b.BackLinked || b.GitDir == "" || r.Head != "refs/heads/main" {
		t.Fatalf("identity: box %+v repo %+v", b, r)
	}
	if b.RepoDev != r.RepoDev || b.RepoIno != r.RepoIno || b.RepoIno == 0 || b.DirIno == r.DirIno {
		t.Fatalf("the box and the checkout are one repository and two directories: %+v %+v", b, r)
	}
	if _, err := g.Identify(t.Context(), filepath.Join(box, "nope")); !errors.Is(err, workstate.ErrBoxMissing) {
		t.Fatalf("missing directory: %v", err)
	}
	if _, err := g.Identify(t.Context(), t.TempDir()); !errors.Is(err, workstate.ErrBoxNotRepository) {
		t.Fatalf("not a repository: %v", err)
	}
}

func TestTreeCleanCountsTrackedChangesUntrackedAndHiddenFilesNotIgnored(t *testing.T) {
	g, _, box := resourceRig(t)
	ctx := t.Context()
	clean := func() bool {
		t.Helper()
		ok, err := g.TreeClean(ctx, box)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !clean() {
		t.Fatal("a fresh box is clean")
	}
	if err := os.MkdirAll(filepath.Join(box, "node_modules", "p"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(box, "node_modules", "p", "i.js"), []byte("xxxx"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(box, ".env"), []byte("K=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !clean() {
		t.Fatal("ignored files do not make the tree unclean")
	}
	entries, total, err := g.Untracked(ctx, box, 20)
	if err != nil || total != 2 || len(entries) != 2 || !entries[0].Ignored || entries[0].Name != "node_modules" || entries[0].Bytes != 4 || !entries[0].Dir {
		t.Fatalf("untracked: %+v %d %v", entries, total, err)
	}
	if err := os.WriteFile(filepath.Join(box, "new.txt"), []byte("n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if clean() {
		t.Fatal("an untracked file makes the tree unclean")
	}
	if err := os.Remove(filepath.Join(box, "new.txt")); err != nil {
		t.Fatal(err)
	}
	git(t, box, "update-index", "--assume-unchanged", "a.txt")
	if clean() {
		t.Fatal("an assume-unchanged file is not clean")
	}
	git(t, box, "update-index", "--no-assume-unchanged", "a.txt")
	git(t, box, "update-index", "--skip-worktree", "a.txt")
	if clean() {
		t.Fatal("a skip-worktree file is not clean")
	}
	git(t, box, "update-index", "--no-skip-worktree", "a.txt")
	if err := os.WriteFile(filepath.Join(box, "a.txt"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if clean() {
		t.Fatal("a modified tracked file is not clean")
	}
}

func TestReleaseRefusesChangesAndKeepsTheBranchThenOpenMarksTheOperation(t *testing.T) {
	g, repo, box := resourceRig(t)
	ctx := t.Context()
	id, err := g.Identify(ctx, box)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(box, "new.txt"), []byte("n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := g.Release(ctx, id.CommonDir, box); err == nil {
		t.Fatal("git refuses to remove a copy with an untracked file, and the code does not force it")
	}
	if _, err := os.Stat(filepath.Join(box, "new.txt")); err != nil {
		t.Fatal("the refused release changed the copy")
	}
	if err := os.Remove(filepath.Join(box, "new.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(box, ".env"), []byte("K=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := g.Release(ctx, id.CommonDir, box); err != nil {
		t.Fatalf("a clean copy with ignored data goes: %v", err)
	}
	if _, err := os.Stat(box); !os.IsNotExist(err) {
		t.Fatalf("the directory is gone: %v", err)
	}
	if reg, err := g.Registered(ctx, id.CommonDir, box); err != nil || reg.Registered {
		t.Fatalf("registered after release: %v %v", reg, err)
	}
	if has, err := g.HasBranch(ctx, repo, "box/x"); err != nil || !has {
		t.Fatalf("the branch stays: %v %v", has, err)
	}
	if err := g.Open(ctx, id.CommonDir, box, "box/x", "op-1"); err != nil {
		t.Fatal(err)
	}
	again, err := g.Identify(ctx, box)
	if err != nil || again.Op != "op-1" || again.Head != "refs/heads/box/x" || !again.BackLinked || again.RepoIno != id.RepoIno {
		t.Fatalf("opened again: %+v %v", again, err)
	}
	if reg, err := g.Registered(ctx, id.CommonDir, box); err != nil || !reg.Registered || reg.Op != "op-1" || reg.Admin != again.GitDir {
		t.Fatalf("registered: %+v %v", reg, err)
	}
	if c, err := g.Commit(ctx, repo, "box/x"); err != nil || len(c) < 7 {
		t.Fatalf("commit %q %v", c, err)
	}
}

func TestStaleRegistrationIsFoundAndDroppedByPath(t *testing.T) {
	g, _, box := resourceRig(t)
	ctx := t.Context()
	id, err := g.Identify(ctx, box)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(box), "other")
	git(t, id.CommonDir, "worktree", "add", "-b", "box/y", other)
	if err := os.RemoveAll(box); err != nil {
		t.Fatal(err)
	}
	reg, err := g.Registered(ctx, id.CommonDir, box)
	if err != nil || !reg.Registered {
		t.Fatalf("a registration of a gone directory is found: %v %v", reg, err)
	}
	if err := g.DropRegistration(ctx, id.CommonDir, box); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if reg, _ := g.Registered(ctx, id.CommonDir, box); reg.Registered {
		t.Fatal("registration still there")
	}
	if reg, _ := g.Registered(ctx, id.CommonDir, other); !reg.Registered {
		t.Fatal("the other worktree was touched")
	}
	if err := os.RemoveAll(other); err != nil {
		t.Fatal(err)
	}
	if err := g.DropRegistration(ctx, id.CommonDir, other); err != nil {
		t.Fatalf("drop other: %v", err)
	}
}
