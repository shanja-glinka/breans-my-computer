package gitbox_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The tests run the real git program in temporary directories and never touch a repository of the machine: they are skipped
// where git is not installed.

type fixedClock struct{}

func (fixedClock) Now() time.Time { return time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC) }

// requireGit skips the test when the git program is not installed.
func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed; the box tests run the real git program")
	}
}

// git runs the git program in dir with a configuration of its own, so nothing of the machine's configuration or its user is read.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_TERMINAL_PROMPT=0"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// rig is a fake home with a real work core store, the box scenario on the real git adapter and a link that records the answers.
type rig struct {
	home   string
	store  *chooserStore
	uc     *workruntime.FolderRequests
	link   *link
	policy workruntime.FolderPolicy
}

// useGit rewires the scenario to another git and a log that is read back as text.
func (r *rig) useGit(git workstate.BoxGit) *bytes.Buffer {
	var logged bytes.Buffer
	r.uc = workruntime.NewFolderRequests(r.link, r.store, r.store, r.policy, nil).WithBox(git).
		WithLogger(slog.New(slog.NewTextHandler(&logged, nil)))
	return &logged
}

// chooserStore is the work store with the registration that lands between the check of a folder and its write switched on by a test.
type chooserStore struct {
	*worksqlite.Store
	registeredBeforeWrite bool
	// registered makes the early look at the work answer that it is registered.
	registered bool
}

func (s *chooserStore) Load(ctx context.Context, workID string) (work.State, error) {
	if s.registered {
		return work.State{}, nil
	}
	return s.Store.Load(ctx, workID)
}

func (s *chooserStore) ChooseFolder(ctx context.Context, workID, path, mode string) (bool, error) {
	if s.registeredBeforeWrite {
		return false, nil
	}
	return s.Store.ChooseFolder(ctx, workID, path, mode)
}

type link struct {
	mu      sync.Mutex
	queue   []workstate.FolderRequest
	answers []workstate.FolderAnswer
}

func (l *link) PollFolders(context.Context, int) (workstate.FolderPoll, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := workstate.FolderPoll{Requests: slices.Clone(l.queue)}
	l.queue = nil
	return out, nil
}

func (l *link) AnswerFolder(_ context.Context, a workstate.FolderAnswer) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.answers = append(l.answers, a)
	return nil
}

func newRig(t *testing.T) *rig {
	t.Helper()
	requireGit(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := worksqlite.Open(t.Context(), filepath.Join(root, "data"), fixedClock{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	chooser := &chooserStore{Store: store}
	lk := &link{}
	policy := workruntime.FolderPolicy{Home: home, UID: os.Getuid()}
	uc := workruntime.NewFolderRequests(lk, chooser, chooser, policy, nil).WithBox(gitbox.New(config.GitEnvironment()))
	return &rig{home: home, store: chooser, uc: uc, link: lk, policy: policy}
}

// repo makes a git repository with one commit, a modified tracked file and an untracked file, so a change of the checkout by a box
// would show.
func (r *rig) repo(t *testing.T, name string, commit bool) string {
	t.Helper()
	dir := filepath.Join(r.home, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q", "-b", "main")
	if commit {
		must(t, os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("rules\n"), 0o600))
		must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o600))
		git(t, dir, "add", ".")
		git(t, dir, "commit", "-q", "-m", "first")
		must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\ntwo (not committed)\n"), 0o600))
		must(t, os.WriteFile(filepath.Join(dir, "scratch.txt"), []byte("untracked\n"), 0o600))
	}
	return dir
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// ask serves one choose request and returns the answer.
func (r *rig) ask(t *testing.T, req workstate.FolderRequest) workstate.FolderAnswer {
	t.Helper()
	r.link.mu.Lock()
	r.link.queue = []workstate.FolderRequest{req}
	n := len(r.link.answers)
	r.link.mu.Unlock()
	if _, err := r.uc.Execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.link.mu.Lock()
	defer r.link.mu.Unlock()
	if len(r.link.answers) != n+1 {
		t.Fatalf("%d answers after the request, want %d", len(r.link.answers), n+1)
	}
	return r.link.answers[n]
}

// snapshot is what a box must not change in the owner's checkout.
type snapshot struct{ head, branch, status, branches, a, scratch string }

func take(t *testing.T, dir string) snapshot {
	t.Helper()
	a, _ := os.ReadFile(filepath.Join(dir, "a.txt"))
	s, _ := os.ReadFile(filepath.Join(dir, "scratch.txt"))
	return snapshot{
		head: git(t, dir, "rev-parse", "HEAD"), branch: git(t, dir, "rev-parse", "--abbrev-ref", "HEAD"),
		status: git(t, dir, "status", "--porcelain"), branches: git(t, dir, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/main"), a: string(a), scratch: string(s),
	}
}

func boxed(workID, path string) workstate.FolderRequest {
	return workstate.FolderRequest{ID: "r-" + workID, WorkID: workID, Kind: workbridgev1.FolderKindChoose, Path: path, Box: true}
}

// A box of a repository is a worktree beside it on its own branch; the checkout of the owner stays as it was, the work is bound to the
// box, and the answer names the folder the owner chose and the branch, never a path (contract points 2c, 2d, 2f).
func TestChooseBoxMakesAWorktreeAndLeavesTheCheckoutAlone(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	before := take(t, repo)
	plan := workruntime.PlanBox(repo, "w-1")
	if plan.Path != filepath.Join(r.home, ".breans-boxes", filepath.Base(plan.Path)) || !strings.HasPrefix(filepath.Base(plan.Path), "shop-") ||
		plan.Branch != "box/"+filepath.Base(plan.Path) {
		t.Fatalf("plan %+v", plan)
	}

	ans := r.ask(t, boxed("w-1", repo))
	if ans.Outcome != workstate.FolderOK || ans.Folder == nil {
		t.Fatalf("answer %+v", ans)
	}
	if f := ans.Folder; f.Name != "shop" || f.Mode != "write" || !f.Repo || f.BoxBranch != plan.Branch || !slices.Equal(f.Docs, []string{"AGENTS.md"}) {
		t.Fatalf("folder %+v", f)
	}
	if take(t, repo) != before {
		t.Fatalf("the checkout of the owner changed:\nbefore %+v\nafter  %+v", before, take(t, repo))
	}
	if got := git(t, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads"); got != "box/"+filepath.Base(plan.Path)+"\nmain" {
		t.Fatalf("branches of the checkout: %q (only the branch of the box is new)", got)
	}
	if got := git(t, plan.Path, "rev-parse", "--abbrev-ref", "HEAD"); got != plan.Branch {
		t.Fatalf("the box is on %q, want %q", got, plan.Branch)
	}
	if got, want := git(t, plan.Path, "rev-parse", "HEAD"), before.head; got != want {
		t.Fatalf("the box starts at %q, want the commit %q", got, want)
	}
	if got := git(t, plan.Path, "status", "--porcelain"); got != "" {
		t.Fatalf("the box is not clean: %q (the changes of the checkout are not committed, so the box does not carry them)", got)
	}
	if path, mode, found, err := r.store.Folder(t.Context(), "w-1"); err != nil || !found || path != plan.Path || mode != "write" {
		t.Fatalf("the work is bound to %q (%s, found %v, %v), want the box %q", path, mode, found, err, plan.Path)
	}
	if strings.Contains(strings.Join([]string{ans.Folder.Name, ans.Folder.BoxBranch, ans.Reason}, "|"), r.home) {
		t.Fatal("the answer names a path")
	}
}

// A folder that is not a repository, one inside a repository and one with no commit are refused as box_not_repository, and nothing is
// made or bound (point 2b).
func TestChooseBoxRefusesWhatIsNotARepositoryWithACommit(t *testing.T) {
	r := newRig(t)
	plain := filepath.Join(r.home, "plain")
	must(t, os.MkdirAll(plain, 0o755))
	empty := r.repo(t, "empty", false)
	inside := r.repo(t, "mono", true)
	must(t, os.MkdirAll(filepath.Join(inside, "pkg"), 0o755))
	for name, dir := range map[string]string{"not a repository": plain, "no commit": empty, "inside a repository": filepath.Join(inside, "pkg")} {
		ans := r.ask(t, boxed("w-"+strings.ReplaceAll(name, " ", "-"), dir))
		if ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonBoxNotRepository || ans.Folder != nil {
			t.Errorf("%s: answer %+v", name, ans)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(r.home, ".breans-boxes")); err == nil && len(entries) > 0 {
		t.Errorf("boxes were made: %v", entries)
	}
	for _, w := range []string{"w-not-a-repository", "w-no-commit", "w-inside-a-repository"} {
		if _, _, found, _ := r.store.Folder(t.Context(), w); found {
			t.Errorf("%s was bound", w)
		}
	}
}

// A directory or a branch of the name the box would take is somebody's: it is neither reused nor removed, the answer is box_failed and
// nothing is bound (point 2c).
func TestChooseBoxNeverTakesAnExistingDirectoryOrBranch(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	plan := workruntime.PlanBox(repo, "w-dir")
	must(t, os.MkdirAll(plan.Path, 0o755)) // an empty one too: git would take it
	must(t, os.WriteFile(filepath.Join(plan.Path, "mine.txt"), []byte("mine"), 0o600))
	before := take(t, repo)
	if ans := r.ask(t, boxed("w-dir", repo)); ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("existing directory: %+v", ans)
	}
	if b, err := os.ReadFile(filepath.Join(plan.Path, "mine.txt")); err != nil || string(b) != "mine" {
		t.Fatalf("the directory of somebody was changed: %q, %v", b, err)
	}
	if _, _, found, _ := r.store.Folder(t.Context(), "w-dir"); found {
		t.Fatal("the work was bound")
	}

	empty := workruntime.PlanBox(repo, "w-empty")
	must(t, os.MkdirAll(empty.Path, 0o755))
	if ans := r.ask(t, boxed("w-empty", repo)); ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("existing empty directory: %+v", ans)
	}
	if _, err := os.Stat(empty.Path); err != nil {
		t.Fatalf("an empty directory of somebody was removed: %v", err)
	}

	taken := workruntime.PlanBox(repo, "w-branch")
	git(t, repo, "branch", taken.Branch)
	if ans := r.ask(t, boxed("w-branch", repo)); ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("existing branch: %+v", ans)
	}
	if _, err := os.Stat(taken.Path); err == nil {
		t.Fatal("a box was made on an existing branch")
	}
	if !strings.Contains(git(t, repo, "branch", "--list", taken.Branch), taken.Branch) {
		t.Fatal("the branch of somebody was deleted")
	}
	if got := take(t, repo); got.head != before.head || got.status != before.status || got.a != before.a {
		t.Fatalf("the checkout changed: %+v", got)
	}
}

// A work that registered between the check of the folder and the write is refused by the write, and the worktree and the branch made
// for the request are taken back; the answer is the refusal of the binding (point 2e).
func TestChooseBoxRemovesTheWorktreeWhenTheBindingIsRefused(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	r.store.registeredBeforeWrite = true
	plan := workruntime.PlanBox(repo, "w-race")
	ans := r.ask(t, boxed("w-race", repo))
	if ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonWorkRegistered {
		t.Fatalf("answer %+v", ans)
	}
	if _, err := os.Stat(plan.Path); !os.IsNotExist(err) {
		t.Fatalf("the worktree stays: %v", err)
	}
	if got := git(t, repo, "branch", "--list"); strings.Contains(got, "box/") {
		t.Fatalf("the branch stays: %q", got)
	}
	if got := git(t, repo, "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 1 {
		t.Fatalf("a worktree stays registered: %q", got)
	}
}

// A work that is registered already is refused before any worktree is made.
func TestChooseBoxRefusesARegisteredWorkBeforeMakingAnything(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	plan := workruntime.PlanBox(repo, "w-reg")
	r.store.registered = true
	ans := r.ask(t, boxed("w-reg", repo))
	if ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonWorkRegistered {
		t.Fatalf("answer %+v", ans)
	}
	if _, err := os.Stat(plan.Path); !os.IsNotExist(err) {
		t.Fatalf("a box was made: %v", err)
	}
	if got := git(t, repo, "for-each-ref", "refs/heads"); strings.Contains(got, "box/") {
		t.Fatalf("a branch was made: %q", got)
	}
}

// Without Box the choose request binds the folder itself and makes no worktree (point 3).
func TestChooseWithoutBoxBindsTheFolderItself(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	before := take(t, repo)
	ans := r.ask(t, workstate.FolderRequest{ID: "r1", WorkID: "w-plain", Kind: workbridgev1.FolderKindChoose, Path: repo})
	if ans.Outcome != workstate.FolderOK || ans.Folder == nil || ans.Folder.Name != "shop" || ans.Folder.BoxBranch != "" || !ans.Folder.Repo {
		t.Fatalf("answer %+v", ans)
	}
	if path, _, found, _ := r.store.Folder(t.Context(), "w-plain"); !found || path != repo {
		t.Fatalf("bound to %q", path)
	}
	if _, err := os.Stat(filepath.Join(r.home, ".breans-boxes")); !os.IsNotExist(err) {
		t.Fatalf("a box directory was made: %v", err)
	}
	if take(t, repo) != before {
		t.Fatal("the checkout changed")
	}
}

// A computer wired without git refuses a box as box_failed.
func TestChooseBoxWithoutGitIsBoxFailed(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	uc := workruntime.NewFolderRequests(r.link, r.store, r.store, workruntime.FolderPolicy{Home: r.home, UID: os.Getuid()}, nil)
	r.uc = uc
	if ans := r.ask(t, boxed("w-nogit", repo)); ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("answer %+v", ans)
	}
	// And a program that does not exist is an error of git, so it is the same word.
	r.uc = workruntime.NewFolderRequests(r.link, r.store, r.store, workruntime.FolderPolicy{Home: r.home, UID: os.Getuid()}, nil).
		WithBox(gitbox.New(config.GitEnvironment()).WithProgram(filepath.Join(r.home, "no-such-git")))
	if ans := r.ask(t, boxed("w-nogit2", repo)); ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("answer %+v", ans)
	}
}

// RemoveWorktree takes back the worktree and the branch and does not fail on what is already gone.
func TestRemoveWorktreeIsIdempotent(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	g := gitbox.New(config.GitEnvironment())
	plan := workruntime.PlanBox(repo, "w-rm")
	must(t, g.AddWorktree(t.Context(), repo, plan.Path, plan.Branch))
	if err := g.AddWorktree(t.Context(), repo, plan.Path, plan.Branch); err == nil {
		t.Fatal("a second worktree on the same path and branch was made")
	}
	must(t, g.RemoveWorktree(t.Context(), repo, plan.Path, plan.Branch, true))
	must(t, g.RemoveWorktree(t.Context(), repo, plan.Path, plan.Branch, true))
	if _, err := os.Stat(plan.Path); !os.IsNotExist(err) {
		t.Fatalf("the worktree stays: %v", err)
	}
}

// writeFile writes a small file and fails the test on error.
func writeFile(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	must(t, os.WriteFile(path, []byte(text), mode))
}

// nothingMade checks that a refused box left nothing on the disk or in the repository: no box directory, no worktree but the main
// one, no branch but main.
func nothingMade(t *testing.T, _ *rig, repo string, plan workruntime.BoxPlan) {
	t.Helper()
	if _, err := os.Lstat(plan.Path); !os.IsNotExist(err) {
		t.Errorf("the box directory stays: %v", err)
	}
	if got := git(t, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads"); got != "main" {
		t.Errorf("branches: %q", got)
	}
	if got := git(t, repo, "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 1 {
		t.Errorf("worktrees: %q", got)
	}
}

// F1: a directory of the boxes that is a link is never followed: not to another folder, not to the checkout itself. Nothing is made
// behind the link, and the answer is box_failed.
func TestChooseBoxRefusesALinkedBoxDirectory(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	elsewhere := filepath.Join(r.home, "elsewhere")
	must(t, os.MkdirAll(elsewhere, 0o755))
	for name, target := range map[string]string{"another folder": elsewhere, "the checkout itself": repo} {
		must(t, os.RemoveAll(filepath.Join(r.home, workruntime.BoxDirName)))
		must(t, os.Symlink(target, filepath.Join(r.home, workruntime.BoxDirName)))
		before := take(t, repo)
		workID := "w-link-" + strings.ReplaceAll(name, " ", "-")
		ans := r.ask(t, boxed(workID, repo))
		if ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonBoxFailed {
			t.Errorf("%s: answer %+v", name, ans)
		}
		if entries, _ := os.ReadDir(target); target == elsewhere && len(entries) != 0 {
			t.Errorf("%s: something was made behind the link: %v", name, entries)
		}
		if _, err := os.Stat(filepath.Join(repo, "shop-"+workID)); err == nil {
			t.Errorf("%s: something was made in the checkout", name)
		}
		if got := take(t, repo); got.head != before.head || got.status != before.status || got.branches != before.branches {
			t.Errorf("%s: the checkout changed: %+v", name, got)
		}
		if got := git(t, repo, "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 1 {
			t.Errorf("%s: a worktree was made: %q", name, got)
		}
		if _, _, found, _ := r.store.Folder(t.Context(), workID); found {
			t.Errorf("%s: the work was bound", name)
		}
	}
}

// F1: a repository that is itself called .breans-boxes is refused; so is a box path that is a link made after the plan was known.
func TestChooseBoxRefusesARepositoryCalledLikeTheBoxDirectory(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, workruntime.BoxDirName, true)
	if ans := r.ask(t, boxed("w-dot", repo)); ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("answer %+v", ans)
	}
	nothingMade(t, r, repo, workruntime.PlanBox(repo, "w-dot"))
	if _, err := os.Stat(filepath.Join(repo, workruntime.BoxDirName)); err == nil {
		t.Fatal("a box directory was made inside the checkout")
	}
}

// F1: the box directory is a link to a folder: refused, and the folder behind it is not changed.
func TestChooseBoxRefusesALinkAtTheBoxPath(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	plan := workruntime.PlanBox(repo, "w-pl")
	elsewhere := filepath.Join(r.home, "elsewhere")
	must(t, os.MkdirAll(elsewhere, 0o755))
	must(t, os.MkdirAll(filepath.Dir(plan.Path), 0o755))
	must(t, os.Symlink(elsewhere, plan.Path))
	if ans := r.ask(t, boxed("w-pl", repo)); ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("answer %+v", ans)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("something was made behind the link: %v", entries)
	}
	if got := git(t, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads"); got != "main" {
		t.Fatalf("branches: %q", got)
	}
}

// F1: a box directory that exists is never accepted, an empty one included, and it stays as it was.
func TestChooseBoxNeverAcceptsAnEmptyDirectoryAtTheBoxPath(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	plan := workruntime.PlanBox(repo, "w-empty-dir")
	must(t, os.MkdirAll(plan.Path, 0o755))
	if ans := r.ask(t, boxed("w-empty-dir", repo)); ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("answer %+v", ans)
	}
	if entries, err := os.ReadDir(plan.Path); err != nil || len(entries) != 0 {
		t.Fatalf("the empty directory was used or removed: %v %v", entries, err)
	}
	if got := git(t, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads"); got != "main" {
		t.Fatalf("branches: %q", got)
	}
}

// F5: the hooks of the repository do not run for the git calls of a box: a post-checkout hook, in the repository and by
// core.hooksPath, that would sleep and leave a mark runs not at all, and the box is made at once.
func TestHooksOfTheRepositoryDoNotRun(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	mark := filepath.Join(r.home, "hook-ran")
	hook := "#!/bin/sh\ntouch '" + mark + "'\nsleep 30\n"
	writeFile(t, filepath.Join(repo, ".git", "hooks", "post-checkout"), hook, 0o755)
	writeFile(t, filepath.Join(repo, ".git", "hooks", "reference-transaction"), hook, 0o755)
	other := filepath.Join(r.home, "other-hooks")
	must(t, os.MkdirAll(other, 0o755))
	writeFile(t, filepath.Join(other, "post-checkout"), hook, 0o755)
	git(t, repo, "config", "core.hooksPath", other)
	start := time.Now()
	ans := r.ask(t, boxed("w-hook", repo))
	if ans.Outcome != workstate.FolderOK {
		t.Fatalf("answer %+v", ans)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("the box took %s: a hook ran", took)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("a hook of the repository ran")
	}
}

// F5: git that keeps its output open through a child, or runs too long, does not hold the caller: the call returns an error within the
// wait of the pipes, not when the child ends.
func TestAChildHoldingThePipeDoesNotBlockTheCaller(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the test runs a shell script as git")
	}
	dir := t.TempDir()
	holder := filepath.Join(dir, "git-holder")
	writeFile(t, holder, "#!/bin/sh\nsleep 25 &\nexit 0\n", 0o755)
	slow := filepath.Join(dir, "git-slow")
	writeFile(t, slow, "#!/bin/sh\nsleep 25\n", 0o755)
	for name, g := range map[string]*gitbox.Git{
		"a child keeps the pipe": gitbox.New(config.GitEnvironment()).WithProgram(holder),
		"git runs too long":      gitbox.New(config.GitEnvironment()).WithProgram(slow).WithTimeout(300 * time.Millisecond),
	} {
		start := time.Now()
		if _, err := g.HasBranch(t.Context(), dir, "box/x"); err == nil {
			t.Errorf("%s: no error", name)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("%s: the call took %s", name, took)
		}
	}
}

// F7: a repository whose folder name ends with a space is a repository; the box is made and its answer carries the name as it is.
func TestChooseBoxOfAFolderWithATrailingSpace(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop ", true)
	ans := r.ask(t, boxed("w-space", repo))
	if ans.Outcome != workstate.FolderOK || ans.Folder == nil || ans.Folder.Name != "shop " || ans.Folder.BoxBranch == "" {
		t.Fatalf("answer %+v", ans)
	}
	if !workbridgev1.ValidBoxBranch(ans.Folder.BoxBranch) || !workbridgev1.ValidFolderChoice(workbridgev1.FolderChoice{Name: ans.Folder.Name, Mode: ans.Folder.Mode, Box: &workbridgev1.FolderBox{Branch: ans.Folder.BoxBranch}}) {
		t.Fatalf("the answer does not fit the wire: %+v", ans.Folder)
	}
	ok, err := gitbox.New(config.GitEnvironment()).HasCommit(t.Context(), repo)
	if err != nil || !ok {
		t.Fatalf("HasCommit(%q) = %v, %v", repo, ok, err)
	}
}

// F6: taking a box back touches the worktree and the branch of this call only: another worktree of the repository whose directory is
// gone stays registered, as git left it.
func TestRollbackLeavesTheOtherWorktreesOfTheRepository(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	stale := filepath.Join(r.home, "stale-tree")
	git(t, repo, "worktree", "add", "-q", "-b", "stale", stale, "HEAD")
	must(t, os.RemoveAll(stale)) // a worktree whose directory is gone: prunable, and not ours
	r.store.registeredBeforeWrite = true
	if ans := r.ask(t, boxed("w-rb", repo)); ans.Reason != workbridgev1.FolderReasonWorkRegistered {
		t.Fatalf("answer %+v", ans)
	}
	if got := git(t, repo, "worktree", "list", "--porcelain"); !strings.Contains(got, "stale-tree") {
		t.Fatalf("the worktree of somebody else was pruned: %q", got)
	}
	if got := git(t, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads"); got != "main\nstale" {
		t.Fatalf("branches: %q", got)
	}
}

// partialGit wraps the real git adapter to act between its steps as another process, or to refuse a removal: beforeAdd runs just before
// the add, afterRemove after the real removal.
type partialGit struct {
	*gitbox.Git
	failRemove  bool
	removed     int
	beforeAdd   func()
	afterRemove func()
	// what the last removal was given.
	removeCtxErr   error
	removedCreated bool
}

func (g *partialGit) AddWorktree(ctx context.Context, repo, path, branch string) error {
	if g.beforeAdd != nil {
		g.beforeAdd()
	}
	return g.Git.AddWorktree(ctx, repo, path, branch)
}

func (g *partialGit) RemoveWorktree(ctx context.Context, repo, path, branch string, created bool) error {
	g.removed++
	g.removeCtxErr = ctx.Err()
	g.removedCreated = created
	if g.failRemove {
		return errors.New("git could not remove the worktree")
	}
	err := g.Git.RemoveWorktree(ctx, repo, path, branch, created)
	if g.afterRemove != nil {
		g.afterRemove()
	}
	return err
}

// fakeGit writes a script that stands in for the git program: it runs the real git for everything but one step, which depends on mode.
// "fail": git worktree add runs for real (it registers the worktree and checks the branch out) and then the script exits with failure,
// as git does when a step after the checkout fails. "hang": the same, but the script then waits until it is stopped, and it touches
// mark once the worktree is made, so a test can cancel the request at that moment. "listfail": git worktree list fails.
func fakeGit(t *testing.T, mode, mark string) string { return fakeGitBranch(t, mode, mark, "") }

// fakeGitBranch is fakeGit with the branch of the box named, for the modes in which another process switches the checkout of the
// owner to it: "steal": git worktree add does not run, the script checks the branch out in the owner's checkout (the repository named
// by -C) and fails; "steal-remove": git worktree remove runs for real, and then the script checks the branch out in the owner's
// checkout, as another process would between the removal and the deletion of the branch.
func fakeGitBranch(t *testing.T, mode, mark, branch string) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	script := "#!/bin/sh\nMODE='" + mode + "'\nBRANCH='" + branch + "'\nREAL='" + realGit + "'\nMARK='" + mark + "'\nargs=\" $* \"\ncase \"$args\" in\n" +
		"*\" worktree add \"*)\n  case \"$MODE\" in\n" +
		"  fail|hang) \"$REAL\" \"$@\" || exit $?; : > \"$MARK\"; if [ \"$MODE\" = hang ]; then sleep 30; fi; exit 1 ;;\n" +
		"  steal) \"$REAL\" -C \"$2\" checkout -q \"$BRANCH\"; exit 1 ;;\n  esac ;;\n" +
		"*\" worktree remove \"*)\n  if [ \"$MODE\" = steal-remove ]; then \"$REAL\" \"$@\" || exit $?; \"$REAL\" -C \"$2\" checkout -q \"$BRANCH\"; exit 0; fi ;;\n" +
		"*\" worktree list \"*)\n  if [ \"$MODE\" = listfail ]; then exit 1; fi ;;\nesac\nexec \"$REAL\" \"$@\"\n"
	path := filepath.Join(t.TempDir(), "git-"+mode)
	writeFile(t, path, script, 0o755)
	return path
}

// F8, F11: the second step of the add fails after git registered the worktree: the adapter takes back its worktree and its branch
// itself, the directory of the boxes made by this call goes, the answer is box_failed, and the next choice succeeds.
func TestChooseBoxTakesBackWhatGitMadeBeforeItFailed(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	mark := filepath.Join(t.TempDir(), "made")
	g := &partialGit{Git: gitbox.New(config.GitEnvironment()).WithProgram(fakeGit(t, "fail", mark))}
	r.useGit(g)
	ans := r.ask(t, boxed("w-part", repo))
	if ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("answer %+v", ans)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatalf("git did not get as far as making the worktree, so the test shows nothing: %v", err)
	}
	nothingMade(t, r, repo, workruntime.PlanBox(repo, "w-part"))
	if _, err := os.Lstat(filepath.Join(r.home, workruntime.BoxDirName)); !os.IsNotExist(err) {
		t.Fatalf("the directory of the boxes made by this call stays: %v", err)
	}
	// The next choice is not refused for what the first one left.
	r.useGit(gitbox.New(config.GitEnvironment()))
	if ans := r.ask(t, boxed("w-part", repo)); ans.Outcome != workstate.FolderOK {
		t.Fatalf("the retry: %+v", ans)
	}
}

// F8: the binding is refused and the box cannot be taken back: the answer is box_failed, not the refusal of the binding, and the log of
// the computer names the path, so the owner can tell why the choice is refused until the box is removed.
func TestChooseBoxSaysBoxFailedAndLogsThePathWhenItCannotTakeTheBoxBack(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	g := &partialGit{Git: gitbox.New(config.GitEnvironment()), failRemove: true}
	logged := r.useGit(g)
	r.store.registeredBeforeWrite = true
	plan := workruntime.PlanBox(repo, "w-stuck")
	ans := r.ask(t, boxed("w-stuck", repo))
	if ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("answer %+v", ans)
	}
	if !strings.Contains(logged.String(), plan.Path) || !strings.Contains(logged.String(), plan.Branch) {
		t.Fatalf("the log does not name the box: %q", logged.String())
	}
	if _, err := os.Stat(plan.Path); err != nil {
		t.Fatalf("a box that could not be taken back must stay for the owner to see: %v", err)
	}
	// Every later choice is refused for that reason, and the owner can tell why from the log.
	r.store.registeredBeforeWrite = false
	if ans := r.ask(t, boxed("w-stuck", repo)); ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("the retry: %+v", ans)
	}
}

// The branch of a box has the form of the wire whatever the folder is called.
func TestChooseBoxBranchHasTheFormOfTheWire(t *testing.T) {
	r := newRig(t)
	for i, name := range []string{"My Shop", "ÉCOLE", "-dash", ".hidden", "a..b", strings.Repeat("n", 120)} {
		repo := r.repo(t, name, true)
		ans := r.ask(t, boxed("w-form-"+strings.Repeat("x", i), repo))
		if ans.Outcome != workstate.FolderOK || ans.Folder == nil || !workbridgev1.ValidBoxBranch(ans.Folder.BoxBranch) {
			t.Errorf("%q: answer %+v", name, ans)
			continue
		}
		if got := git(t, filepath.Join(r.home, workruntime.BoxDirName, filepath.Base(workruntime.PlanBox(repo, "w-form-"+strings.Repeat("x", i)).Path)), "rev-parse", "--abbrev-ref", "HEAD"); got != ans.Folder.BoxBranch {
			t.Errorf("%q: the box is on %q, the answer says %q", name, got, ans.Folder.BoxBranch)
		}
	}
}

// askContext is ask with the context of the pass given by the test.
func (r *rig) askContext(ctx context.Context, t *testing.T, req workstate.FolderRequest) workstate.FolderAnswer {
	t.Helper()
	r.link.mu.Lock()
	r.link.queue = []workstate.FolderRequest{req}
	n := len(r.link.answers)
	r.link.mu.Unlock()
	if _, err := r.uc.Execute(ctx); err != nil {
		t.Fatal(err)
	}
	r.link.mu.Lock()
	defer r.link.mu.Unlock()
	if len(r.link.answers) != n+1 {
		t.Fatalf("%d answers after the request, want %d", len(r.link.answers), n+1)
	}
	return r.link.answers[n]
}

// F8: the request is cancelled while git is making the worktree (after git registered it): the cleanup of the add does not ride on the
// cancelled context, so everything this call made is taken back.
func TestUndoRunsOnAContextThatIsNotCancelledAfterAFailedAdd(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	mark := filepath.Join(t.TempDir(), "made")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(mark); err == nil {
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	g := &partialGit{Git: gitbox.New(config.GitEnvironment()).WithProgram(fakeGit(t, "hang", mark))}
	r.useGit(g)
	ans := r.askContext(ctx, t, boxed("w-cancel", repo))
	if ctx.Err() == nil {
		t.Fatal("the request was not cancelled")
	}
	if ans.Reason != workbridgev1.FolderReasonBoxFailed || g.removeCtxErr != nil {
		t.Fatalf("answer %+v, context of the cleanup: %v", ans, g.removeCtxErr)
	}
	nothingMade(t, r, repo, workruntime.PlanBox(repo, "w-cancel"))
	if _, err := os.Lstat(filepath.Join(r.home, workruntime.BoxDirName)); !os.IsNotExist(err) {
		t.Fatalf("the directory of the boxes made by this call stays: %v", err)
	}
}

// F8: a stat that fails for another reason than the absence of the directory is a failure of the cleanup, not a cleanup: the answer is
// box_failed and the log names the path.
func TestUndoTreatsAStatErrorAsACleanupFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a directory without permissions stops nobody who is root")
	}
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	boxes := filepath.Join(r.home, workruntime.BoxDirName)
	g := &partialGit{Git: gitbox.New(config.GitEnvironment())}
	// The directory of the boxes loses its permissions after git has taken the worktree back, so the stat of the box fails with EACCES.
	g.afterRemove = func() { must(t, os.Chmod(boxes, 0o000)) }
	t.Cleanup(func() { _ = os.Chmod(boxes, 0o700) })
	logged := r.useGit(g)
	r.store.registeredBeforeWrite = true
	ans := r.ask(t, boxed("w-eacces", repo))
	if ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("answer %+v", ans)
	}
	if !strings.Contains(logged.String(), boxes) || !strings.Contains(logged.String(), "permission denied") {
		t.Fatalf("the log does not name the box and the failure: %q", logged.String())
	}
}

// F11: another process makes the branch of the box between the check and the add. The add refuses, and the branch of the other
// process is neither used nor deleted; only the reserved directory of this call goes.
func TestAForeignBranchMadeBetweenTheCheckAndTheAddSurvives(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	plan := workruntime.PlanBox(repo, "w-foreign")
	g := &partialGit{Git: gitbox.New(config.GitEnvironment())}
	g.beforeAdd = func() { git(t, repo, "branch", plan.Branch, "HEAD") }
	logged := r.useGit(g)
	ans := r.ask(t, boxed("w-foreign", repo))
	if ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonBoxFailed || g.removedCreated {
		t.Fatalf("answer %+v, created %v", ans, g.removedCreated)
	}
	if got := git(t, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads"); got != plan.Branch+"\nmain" {
		t.Fatalf("the branch of the other process did not survive: %q", got)
	}
	if _, err := os.Lstat(plan.Path); !os.IsNotExist(err) {
		t.Fatalf("the reserved directory stays: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(r.home, workruntime.BoxDirName)); !os.IsNotExist(err) {
		t.Fatalf("the directory of the boxes made by this call stays: %v", err)
	}
	if got := git(t, repo, "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 1 {
		t.Fatalf("worktrees: %q", got)
	}
	if !strings.Contains(logged.String(), plan.Branch) || !strings.Contains(logged.String(), "left alone") {
		t.Fatalf("the log does not say the branch was left alone: %q", logged.String())
	}
}

// F11: RemoveWorktree takes back what AddWorktree of this call made when it is told so (created), the worktree and the branch; and when
// it is not told so it touches nothing of the repository, a worktree and a branch of that name that stand there included, because
// they may be another process's.
func TestRemoveWorktreeTakesBackOnlyWhatTheCallerSaysItMade(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	g := gitbox.New(config.GitEnvironment())
	plan := workruntime.PlanBox(repo, "w-own")
	must(t, os.MkdirAll(plan.Path, 0o755))
	must(t, g.AddWorktree(t.Context(), repo, plan.Path, plan.Branch))
	before := git(t, repo, "worktree", "list", "--porcelain")
	must(t, g.RemoveWorktree(t.Context(), repo, plan.Path, plan.Branch, false))
	if after := git(t, repo, "worktree", "list", "--porcelain"); after != before || !strings.Contains(git(t, repo, "branch", "--list", plan.Branch), plan.Branch) {
		t.Fatalf("a removal that was not told the add succeeded changed the repository:\n%s\n%s", before, after)
	}
	must(t, g.RemoveWorktree(t.Context(), repo, plan.Path, plan.Branch, true))
	nothingMade(t, r, repo, plan)
}

// F11: the branch exists already (made by another process): AddWorktree refuses at its first step, makes nothing, and the branch, its
// commit and the reserved directory are as they were.
func TestAddWorktreeRefusesAnExistingBranchAndMakesNothing(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	g := gitbox.New(config.GitEnvironment())
	plan := workruntime.PlanBox(repo, "w-have")
	must(t, os.MkdirAll(plan.Path, 0o755))
	git(t, repo, "branch", plan.Branch, "HEAD")
	tip := git(t, repo, "rev-parse", plan.Branch)
	if err := g.AddWorktree(t.Context(), repo, plan.Path, plan.Branch); err == nil {
		t.Fatal("a worktree was made on a branch that exists")
	}
	if git(t, repo, "rev-parse", plan.Branch) != tip || git(t, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads") != plan.Branch+"\nmain" {
		t.Fatal("the branch changed")
	}
	if got := git(t, repo, "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 1 {
		t.Fatalf("worktrees: %q", got)
	}
	if entries, err := os.ReadDir(plan.Path); err != nil || len(entries) != 0 {
		t.Fatalf("the reserved directory was touched: %v %v", entries, err)
	}
}

// F11: between the reservation and the add another process makes a worktree in our reserved directory on the very branch we meant to
// make (git worktree add -b). Our add fails at its branch step; the worktree and the branch of the other process survive with their
// files, the answer is box_failed, the work is not bound, and the log names the path.
func TestAForeignWorktreeInTheReservedDirectorySurvives(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	plan := workruntime.PlanBox(repo, "w-race")
	g := &partialGit{Git: gitbox.New(config.GitEnvironment())}
	g.beforeAdd = func() { git(t, repo, "worktree", "add", "-q", "-b", plan.Branch, plan.Path, "HEAD") }
	logged := r.useGit(g)
	ans := r.ask(t, boxed("w-race", repo))
	if ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("answer %+v", ans)
	}
	if got := git(t, repo, "worktree", "list", "--porcelain"); !strings.Contains(got, plan.Path) || !strings.Contains(got, "branch refs/heads/"+plan.Branch) {
		t.Fatalf("the worktree of the other process did not survive: %q", got)
	}
	if got := git(t, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads"); got != plan.Branch+"\nmain" {
		t.Fatalf("the branch of the other process did not survive: %q", got)
	}
	if _, err := os.Stat(filepath.Join(plan.Path, "a.txt")); err != nil {
		t.Fatalf("the files of the other process are gone: %v", err)
	}
	if !strings.Contains(logged.String(), plan.Path) {
		t.Fatalf("the log does not name the path: %q", logged.String())
	}
	if _, _, found, _ := r.store.Folder(t.Context(), "w-race"); found {
		t.Fatal("the work was bound")
	}
}

// F13, F15: the worktree list cannot be read when the box is taken back after a refused binding: the worktree is still removed by
// its path (it is this call's), but the branch is not deleted, because it cannot be proven free of another worktree; the failure of
// the list is the error returned.
func TestRemoveWorktreeStillRemovesTheWorktreeWhenTheListFails(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	plan := workruntime.PlanBox(repo, "w-list")
	must(t, os.MkdirAll(plan.Path, 0o755))
	must(t, gitbox.New(config.GitEnvironment()).AddWorktree(t.Context(), repo, plan.Path, plan.Branch))
	broken := gitbox.New(config.GitEnvironment()).WithProgram(fakeGit(t, "listfail", filepath.Join(t.TempDir(), "unused")))
	if err := broken.RemoveWorktree(t.Context(), repo, plan.Path, plan.Branch, true); err == nil {
		t.Fatal("the failure of the list was not reported")
	}
	if _, err := os.Lstat(plan.Path); !os.IsNotExist(err) {
		t.Fatalf("the worktree was not removed: %v", err)
	}
	if got := git(t, repo, "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 1 {
		t.Fatalf("the worktree stays registered: %q", got)
	}
	if got := git(t, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads"); got != plan.Branch+"\nmain" {
		t.Fatalf("the branch that could not be proven free was deleted: %q", got)
	}
}

// F15: after our branch is made, another process checks it out in the owner's checkout and the second step of our add fails. The
// branch is not deleted (it would break the HEAD of the owner), the HEAD of the owner still resolves, the answer is box_failed, and
// the log names the path. The reserved directory, empty, goes.
func TestABranchCheckedOutInTheOwnersCheckoutSurvivesAFailedAdd(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	plan := workruntime.PlanBox(repo, "w-steal")
	logged := r.useGit(gitbox.New(config.GitEnvironment()).WithProgram(fakeGitBranch(t, "steal", "", plan.Branch)))
	ans := r.ask(t, boxed("w-steal", repo))
	if ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("answer %+v", ans)
	}
	if got := git(t, repo, "rev-parse", "--abbrev-ref", "HEAD"); got != plan.Branch {
		t.Fatalf("the checkout of the owner is on %q: the test did not switch it", got)
	}
	git(t, repo, "rev-parse", "HEAD") // the HEAD of the owner still resolves
	if got := git(t, repo, "branch", "--list", plan.Branch); !strings.Contains(got, plan.Branch) {
		t.Fatalf("the branch checked out by another process was deleted: %q", got)
	}
	if _, err := os.Lstat(plan.Path); !os.IsNotExist(err) {
		t.Fatalf("the reserved directory stays: %v", err)
	}
	if !strings.Contains(logged.String(), plan.Path) {
		t.Fatalf("the log does not name the path: %q", logged.String())
	}
	if _, _, found, _ := r.store.Folder(t.Context(), "w-steal"); found {
		t.Fatal("the work was bound")
	}
}

// F15: the binding is refused, and between the removal of the worktree and the deletion of the branch another process checks the
// branch out in the owner's checkout: the branch stays, the HEAD of the owner resolves, the answer is box_failed (the box could not be
// taken back) and the log names the path.
func TestABranchCheckedOutElsewhereSurvivesTheRollbackOfARefusedBinding(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	plan := workruntime.PlanBox(repo, "w-steal2")
	logged := r.useGit(gitbox.New(config.GitEnvironment()).WithProgram(fakeGitBranch(t, "steal-remove", "", plan.Branch)))
	r.store.registeredBeforeWrite = true
	ans := r.ask(t, boxed("w-steal2", repo))
	if ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonBoxFailed {
		t.Fatalf("answer %+v", ans)
	}
	if got := git(t, repo, "rev-parse", "--abbrev-ref", "HEAD"); got != plan.Branch {
		t.Fatalf("the checkout of the owner is on %q: the test did not switch it", got)
	}
	git(t, repo, "rev-parse", "HEAD")
	if got := git(t, repo, "branch", "--list", plan.Branch); !strings.Contains(got, plan.Branch) {
		t.Fatalf("the branch checked out by another process was deleted: %q", got)
	}
	if !strings.Contains(logged.String(), plan.Path) {
		t.Fatalf("the log does not name the path: %q", logged.String())
	}
}

// F16: the ref of the branch was replaced by a symbolic ref to main before the rollback: the rollback deletes the symbolic ref and not
// main, which stays with the same tip.
func TestRollbackOfABranchReplacedBySymbolicRefDoesNotTakeMainWithIt(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	g := gitbox.New(config.GitEnvironment())
	plan := workruntime.PlanBox(repo, "w-sym")
	must(t, os.MkdirAll(plan.Path, 0o755))
	must(t, g.AddWorktree(t.Context(), repo, plan.Path, plan.Branch))
	tip := git(t, repo, "rev-parse", "refs/heads/main")
	git(t, repo, "symbolic-ref", "refs/heads/"+plan.Branch, "refs/heads/main")
	if got := git(t, repo, "symbolic-ref", "refs/heads/"+plan.Branch); got != "refs/heads/main" {
		t.Fatalf("the test did not replace the ref: %q", got)
	}
	must(t, g.RemoveWorktree(t.Context(), repo, plan.Path, plan.Branch, true))
	if got := git(t, repo, "rev-parse", "refs/heads/main"); got != tip {
		t.Fatalf("main moved or is gone: %q, want %q", got, tip)
	}
	if got := git(t, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads"); got != "main" {
		t.Fatalf("branches: %q", got)
	}
	if got := git(t, repo, "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 1 {
		t.Fatalf("worktrees: %q", got)
	}
}

// F12: a path with a line feed in it is found in the worktree list: the rollback of a box whose parent directory holds one takes the
// worktree and the branch back.
func TestRollbackFindsAWorktreeWhosePathHoldsALineFeed(t *testing.T) {
	r := newRig(t)
	parent := filepath.Join(r.home, "par\nent") //nolint:gocritic // the line feed in the name is the case under test
	must(t, os.MkdirAll(parent, 0o755))
	repo := filepath.Join(parent, "shop")
	must(t, os.MkdirAll(repo, 0o755))
	git(t, repo, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(repo, "a.txt"), "one\n", 0o600)
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "first")
	r.store.registeredBeforeWrite = true
	plan := workruntime.PlanBox(repo, "w-lf")
	if ans := r.ask(t, boxed("w-lf", repo)); ans.Reason != workbridgev1.FolderReasonWorkRegistered {
		t.Fatalf("answer %+v", ans)
	}
	nothingMade(t, r, repo, plan)
	// And directly: the worktree is listed and removed by its path.
	g := gitbox.New(config.GitEnvironment())
	must(t, os.MkdirAll(plan.Path, 0o755))
	must(t, g.AddWorktree(t.Context(), repo, plan.Path, plan.Branch))
	must(t, g.RemoveWorktree(t.Context(), repo, plan.Path, plan.Branch, true))
	nothingMade(t, r, repo, plan)
}

// F10: a folder whose name the wire refuses is refused on the computer before anything is bound or made, for a plain choice and for a
// box: the reason is name_invalid, nothing is stored, nothing is made.
func TestAFolderWithAControlCharacterInItsNameIsRefusedBeforeAnythingIsBound(t *testing.T) {
	r := newRig(t)
	for _, name := range []string{"a\nb", "a\u0085b", "a\x1bb", "a\x7fb"} {
		repo := r.repo(t, name, true)
		for _, box := range []bool{false, true} {
			workID := "w-name-" + strings.NewReplacer("\n", "n", "\u0085", "c", "\x1b", "e", "\x7f", "d").Replace(name)
			if box {
				workID += "-box"
			}
			req := workstate.FolderRequest{ID: "r-" + workID, WorkID: workID, Kind: workbridgev1.FolderKindChoose, Path: repo, Box: box}
			ans := r.ask(t, req)
			if ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonNameInvalid || ans.Folder != nil {
				t.Errorf("%q box=%v: answer %+v", name, box, ans)
			}
			if _, _, found, _ := r.store.Folder(t.Context(), workID); found {
				t.Errorf("%q box=%v: the folder was bound", name, box)
			}
			if !workbridgev1.ValidFolderReason(ans.Reason) {
				t.Errorf("reason %q is not a fixed word", ans.Reason)
			}
		}
		if _, err := os.Lstat(filepath.Join(r.home, workruntime.BoxDirName)); !os.IsNotExist(err) {
			t.Errorf("%q: a box directory was made: %v", name, err)
		}
	}
}

// configBytes reads the configuration file of a repository.
func configBytes(t *testing.T, repo string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repo, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// trackingRepo makes the repository of a box test as an owner who has it set up to track: branch.autoSetupMerge=always, an origin and
// a current branch with an upstream.
func (r *rig) trackingRepo(t *testing.T) string {
	t.Helper()
	repo := r.repo(t, "shop", true)
	remote := filepath.Join(t.TempDir(), "origin.git")
	must(t, os.MkdirAll(remote, 0o755))
	git(t, remote, "init", "-q", "--bare")
	git(t, repo, "remote", "add", "origin", remote)
	git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	git(t, repo, "config", "branch.main.remote", "origin")
	git(t, repo, "config", "branch.main.merge", "refs/heads/main")
	git(t, repo, "config", "branch.autoSetupMerge", "always")
	git(t, repo, "config", "branch.autoSetupRebase", "always")
	return repo
}

// noBoxLeft checks that after a rollback git lists no ref of the box branch and no worktree of the box.
func noBoxLeft(t *testing.T, repo string, plan workruntime.BoxPlan) {
	t.Helper()
	if got := git(t, repo, "show-ref"); strings.Contains(got, "refs/heads/box/") || strings.Contains(got, plan.Branch) {
		t.Errorf("a ref of the box branch stays:\n%s", got)
	}
	if got := git(t, repo, "worktree", "list", "--porcelain"); strings.Contains(got, plan.Path) || strings.Contains(got, plan.Branch) || strings.Count(got, "worktree ") != 1 {
		t.Errorf("a worktree of the box stays:\n%s", got)
	}
}

// F14: with branch.autoSetupMerge=always and a current branch that tracks an upstream, a successful box choice leaves the bytes of
// .git/config of the owner's repository as they were: the branch of the box is made without tracking, and no section is written.
func TestSuccessfulBoxChoiceLeavesTheConfigOfTheCheckoutAlone(t *testing.T) {
	r := newRig(t)
	repo := r.trackingRepo(t)
	before := configBytes(t, repo)
	ans := r.ask(t, boxed("w-cfg", repo))
	if ans.Outcome != workstate.FolderOK || ans.Folder == nil || ans.Folder.BoxBranch == "" {
		t.Fatalf("answer %+v", ans)
	}
	if after := configBytes(t, repo); !bytes.Equal(before, after) {
		t.Fatalf(".git/config changed:\n--- before\n%s--- after\n%s", before, after)
	}
	if bytes.Contains(configBytes(t, repo), []byte(`[branch "box/`)) {
		t.Fatal("a section of the box branch was written")
	}
}

// F14: a [branch "box/..."] section that stood in the configuration before (it names no ref) is there byte for byte after a rollback,
// whether the binding was refused or the second step of the add failed, and git shows no ref and no worktree of the box.
func TestRollbackLeavesAnExistingBranchSectionAndLeavesNoRef(t *testing.T) {
	for _, how := range []string{"binding refused", "second step failed"} {
		t.Run(how, func(t *testing.T) {
			r := newRig(t)
			repo := r.trackingRepo(t)
			plan := workruntime.PlanBox(repo, "w-sect")
			git(t, repo, "config", "branch."+plan.Branch+".remote", "origin")
			git(t, repo, "config", "branch."+plan.Branch+".merge", "refs/heads/elsewhere")
			before := configBytes(t, repo)
			if !bytes.Contains(before, []byte(`[branch "`+plan.Branch+`"]`)) {
				t.Fatalf("the section was not written by the test:\n%s", before)
			}
			var wantReason string
			if how == "binding refused" {
				r.store.registeredBeforeWrite = true
				wantReason = workbridgev1.FolderReasonWorkRegistered
			} else {
				r.useGit(gitbox.New(config.GitEnvironment()).WithProgram(fakeGit(t, "fail", filepath.Join(t.TempDir(), "made"))))
				wantReason = workbridgev1.FolderReasonBoxFailed
			}
			if ans := r.ask(t, boxed("w-sect", repo)); ans.Outcome != workstate.FolderRefused || ans.Reason != wantReason {
				t.Fatalf("answer %+v, want %s", ans, wantReason)
			}
			if after := configBytes(t, repo); !bytes.Equal(before, after) {
				t.Fatalf(".git/config changed by the rollback:\n--- before\n%s--- after\n%s", before, after)
			}
			noBoxLeft(t, repo, plan)
		})
	}
}
