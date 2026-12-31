//go:build providersmoke

package codexcli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// TestSmokeCodexGitInABox runs git in the real Codex sandbox (`codex sandbox`, no model, no login) inside a git worktree whose
// repository lies outside the folder: without the git directory among the read roots git refuses, with it git reads the
// repository and cannot write it (IMPL-071, N17). Run with -tags providersmoke.
func TestSmokeCodexGitInABox(t *testing.T) {
	codex, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex is not installed")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, box, session := filepath.Join(root, "repo"), filepath.Join(root, "boxes", "b1"), filepath.Join(root, "session")
	for _, d := range []string{repo, session, filepath.Join(root, "codex-home"), filepath.Join(root, "home")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	git := func(dir string, args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git(repo, "init", "-q")
	git(repo, "symbolic-ref", "HEAD", "refs/heads/main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(repo, "add", "-A")
	git(repo, "commit", "-q", "-m", "first commit")
	git(repo, "worktree", "add", "-q", "-b", "box/one", box)
	if err := os.WriteFile(filepath.Join(box, "a.txt"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitPath, _ := exec.LookPath("git")
	// The view the computer makes for a box (package gitview), made here by hand: a configuration of its own, a copy
	// of HEAD, and links to the objects and the refs of the repository.
	view := filepath.Join(root, "gitview")
	if err := os.MkdirAll(view, 0o700); err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(repo, ".git")
	for name, text := range map[string]string{"config": "[core]\n\trepositoryformatversion = 0\n\tbare = false\n", "HEAD": "ref: refs/heads/main\n"} {
		if err := os.WriteFile(filepath.Join(view, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"objects", "refs"} {
		if err := os.Symlink(filepath.Join(gitDir, name), filepath.Join(view, name)); err != nil {
			t.Fatal(err)
		}
	}
	// Every status is the status of git itself; the commit says why it failed.
	script := "git status --short; echo status=$?; git log --oneline -1; echo log=$?; git diff --stat >/dev/null; echo diff=$?; git cat-file -p HEAD:a.txt; echo show=$?; cat " + filepath.Join(gitDir, "config") + " >/dev/null 2>&1; echo readconfig=$?; cat " + filepath.Join(gitDir, "worktrees", "b1", "logs", "HEAD") + " >/dev/null 2>&1; echo readlogs=$?; git commit -q -am x; echo commit=$?"
	run := func(gitReads, gitEnv []string) string {
		ws := orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceWrite, Folder: box, Session: session, ReadRoots: roots(), GitReads: gitReads, GitEnv: gitEnv, Program: nativeExecutable(codex), DenyGlobs: orch.WorkspaceDenyGlobs(), NoWriteGlobs: orch.WorkspaceNoWriteGlobs()}
		if err := ws.Validate(); err != nil {
			t.Fatalf("profile: %v", err)
		}
		argv := []string{"sandbox", "-P", workPermissions, "-C", box}
		for _, s := range workspaceSettings(ws, nil) {
			argv = append(argv, "-c", s)
		}
		argv = append(argv, "--", "/bin/sh", "-c", script)
		cmd := exec.Command(codex, argv...)
		cmd.Dir = box
		cmd.Env = append([]string{"PATH=" + filepath.Dir(gitPath) + ":" + os.Getenv("PATH"), "HOME=" + filepath.Join(root, "home"), "CODEX_HOME=" + filepath.Join(root, "codex-home"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid"}, gitEnv...)
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	headBefore := headOf(t, box)
	closed := run(nil, nil)
	t.Logf("without the view:\n%s", closed)
	worktree := filepath.Join(gitDir, "worktrees", "b1")
	open := run([]string{view, filepath.Join(worktree, "HEAD"), filepath.Join(worktree, "index"), filepath.Join(worktree, "commondir"), filepath.Join(worktree, "gitdir"), filepath.Join(gitDir, "objects"), filepath.Join(gitDir, "refs")}, []string{"GIT_COMMON_DIR=" + view, "GIT_OPTIONAL_LOCKS=0"})
	t.Logf("with the view:\n%s", open)
	if strings.Contains(closed, "status=0") {
		t.Fatalf("git worked without the view: the case does not show the defect")
	}
	for _, want := range []string{" M a.txt", "status=0", "first commit", "log=0", "diff=0", "show=0"} {
		if !strings.Contains(open, want) {
			t.Fatalf("git with the view lacks %q", want)
		}
	}
	// The configuration of the owner's repository stays closed, and the commit is refused because git may not write.
	if !strings.Contains(open, "readlogs=1") {
		t.Fatal("the tools read the log of the worktree")
	}
	if !strings.Contains(open, "readconfig=1") {
		t.Fatal("the tools read the configuration of the owner's repository")
	}
	if strings.Contains(open, "commit=0") || !strings.Contains(open, "commit=") || headOf(t, box) != headBefore {
		t.Fatal("the sandbox let git commit into the owner's repository, or the commit did not run")
	}
	if !strings.Contains(open, "Operation not permitted") && !strings.Contains(open, "Permission denied") && !strings.Contains(open, "Read-only") {
		t.Fatalf("the commit failed for another reason than a refused write")
	}
	// The positive control: the same commit with the same identity succeeds outside the sandbox, on the real repository.
	control := exec.Command("git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-am", "x")
	control.Dir = box
	control.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := control.CombinedOutput(); err != nil || headOf(t, box) == headBefore {
		t.Fatalf("the control commit outside the sandbox failed: %v\n%s", err, out)
	}
}

// roots are the toolchain roots of this machine that exist.
func roots() []string {
	var out []string
	for _, p := range []string{"/opt/homebrew", "/usr/local", "/Library/Developer/CommandLineTools", "/Applications/Xcode.app"} {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			out = append(out, r)
		}
	}
	return out
}

// headOf returns the commit the box stands on.
func headOf(t *testing.T, box string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", box, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}
