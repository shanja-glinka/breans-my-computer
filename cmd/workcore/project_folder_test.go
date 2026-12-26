package main

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// folderAnswers keeps the folder answers sent to Core.
type folderAnswers struct{ sent []workstate.FolderAnswer }

func (*folderAnswers) PollFolders(context.Context, int) (workstate.FolderPoll, error) {
	return workstate.FolderPoll{}, nil
}

func (f *folderAnswers) AnswerFolder(_ context.Context, a workstate.FolderAnswer) error {
	f.sent = append(f.sent, a)
	return nil
}

// projectRig prepares folders over a real store and the git of this computer. The home of the owner holds a git configuration that would
// break a commit made with it.
type projectRig struct {
	home    string
	host    *creationHost
	link    *folderAnswers
	folders *workruntime.ProjectFolders
}

func newProjectRig(t *testing.T) *projectRig {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(home, "hooks")
	if err := os.Mkdir(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	config := "[commit]\n\tgpgsign = true\n[core]\n\thooksPath = " + hooks + "\n[user]\n\tname = Owner\n[init]\n\tdefaultBranch = trunk\n"
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &projectRig{home: home, host: openCreationHost(t, secureDir(t), stubAssemblies{}), link: &folderAnswers{}}
	git := gitbox.New([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_TERMINAL_PROMPT=0"})
	store := r.host.store
	r.folders = workruntime.NewProjectFolders(store, store, store, workruntime.FolderPolicy{Home: home, UID: os.Getuid()}, git, r.link, slog.New(slog.DiscardHandler))
	return r
}

func (r *projectRig) prepare(t *testing.T, workID string, wish workbridgev1.ProjectFolder) string {
	t.Helper()
	if err := r.folders.Prepare(t.Context(), workID, workbridgev1.WorkspaceWrite, wish, false); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	path, mode, found, err := r.host.store.Folder(t.Context(), workID)
	if err != nil || !found || mode != workbridgev1.WorkspaceWrite {
		t.Fatalf("the folder of %s: %q %q %v %v", workID, path, mode, found, err)
	}
	return path
}

func (r *projectRig) projects(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(r.home, "Breans"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".breans-boxes") {
			names = append(names, e.Name())
		}
	}
	return names
}

const (
	projectWork = "11111111-1111-4111-8111-111111111111"
	secondWork  = "22222222-2222-4222-8222-222222222222"
)

// A new project gets a folder of its own with one empty commit of the product and a copy for the work; a taken name gets a number, and a
// repeat takes the same folder.
func TestANewProjectGetsItsFolderOnce(t *testing.T) {
	r := newProjectRig(t)
	taken := filepath.Join(r.home, "Breans", "Кофейня")
	if err := os.MkdirAll(taken, 0o700); err != nil {
		t.Fatal(err)
	}
	wish := workbridgev1.ProjectFolder{Name: "Кофейня"}
	path := r.prepare(t, projectWork, wish)
	if again := r.prepare(t, projectWork, wish); again != path {
		t.Fatalf("a repeat took %q, not %q", again, path)
	}
	if got := r.projects(t); !slices.Equal(got, []string{"Кофейня", "Кофейня 2"}) {
		t.Fatalf("projects %q", got)
	}
	if entries, err := os.ReadDir(taken); err != nil || len(entries) != 0 {
		t.Fatalf("the folder with the taken name was used: %v %v", entries, err)
	}
	out, err := exec.CommandContext(t.Context(), "git", "-C", path, "log", "--format=%an %s").Output()
	if err != nil || string(out) != "Breans New project\n" {
		t.Fatalf("history %q %v", out, err)
	}
	last := r.link.sent[len(r.link.sent)-1]
	if last.Folder == nil || last.Folder.Name != "Кофейня 2" || last.Folder.BoxBranch == "" || strings.Contains(last.Folder.Name, "/") {
		t.Fatalf("Core was told %+v", last.Folder)
	}
	// Another work goes on with the same project, in a copy of its own.
	second := r.prepare(t, secondWork, workbridgev1.ProjectFolder{SameAsWorkID: projectWork})
	if second == path || filepath.Dir(second) != filepath.Dir(path) || len(r.projects(t)) != 2 {
		t.Fatalf("the second work took %q beside %q, projects %q", second, path, r.projects(t))
	}
}

// A stop at any step of the preparation leaves no second project: the next pass takes up what the first one made.
func TestAStoppedPreparationGoesOn(t *testing.T) {
	r := newProjectRig(t)
	path := r.prepare(t, projectWork, workbridgev1.ProjectFolder{Name: "Shop"})
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	// The program stopped before it bound the folder: a store that knows nothing meets the project and its copy on the disk.
	fresh := newProjectRig(t)
	fresh.home = r.home
	store := fresh.host.store
	git := gitbox.New([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.home})
	fresh.folders = workruntime.NewProjectFolders(store, store, store, workruntime.FolderPolicy{Home: r.home, UID: os.Getuid()}, git, fresh.link, slog.New(slog.DiscardHandler))
	if again := fresh.prepare(t, projectWork, workbridgev1.ProjectFolder{Name: "Shop"}); again != path {
		t.Fatalf("took %q, not %q", again, path)
	}
	if got := r.projects(t); !slices.Equal(got, []string{"Shop"}) {
		t.Fatalf("projects %q", got)
	}
}

// gitOut runs git in dir and returns what it printed.
func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// afterStop is the program started again over a store that knows nothing of the projects on the disk.
func (r *projectRig) afterStop(t *testing.T) *projectRig {
	t.Helper()
	fresh := newProjectRig(t)
	fresh.home = r.home
	store := fresh.host.store
	git := gitbox.New([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.home})
	fresh.folders = workruntime.NewProjectFolders(store, store, store, workruntime.FolderPolicy{Home: r.home, UID: os.Getuid()}, git, fresh.link, slog.New(slog.DiscardHandler))
	return fresh
}

// A stop while git was making the copy leaves its branch and, at most, half of its files: the next pass finishes that very copy. A copy somebody
// made of the branch in another place is not touched.
func TestAStoppedCopyIsFinished(t *testing.T) {
	r := newProjectRig(t)
	first := workbridgev1.ProjectFolder{Name: "Shop"}
	r.prepare(t, projectWork, first)
	repo := filepath.Join(r.home, "Breans", "Shop")
	if err := os.WriteFile(filepath.Join(repo, "index.html"), []byte("shop"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitOut(t, repo, "add", ".")
	gitOut(t, repo, "commit", "-q", "-m", "page")
	again := workbridgev1.ProjectFolder{SameAsWorkID: projectWork}
	path := r.prepare(t, secondWork, again)
	branch := gitOut(t, path, "symbolic-ref", "--short", "HEAD")
	for name, stop := range map[string]func(){
		"only the branch": func() {
			gitOut(t, repo, "worktree", "remove", "--force", "--force", path)
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"half of the files": func() {
			admin := gitOut(t, path, "rev-parse", "--absolute-git-dir")
			if err := os.WriteFile(filepath.Join(admin, "locked"), []byte("initializing"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(path, "index.html")); err != nil {
				t.Fatal(err)
			}
		},
		"the directory is gone": func() {
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
		},
	} {
		stop()
		fresh := r.afterStop(t)
		fresh.prepare(t, projectWork, first)
		if got := fresh.prepare(t, secondWork, again); got != path || gitOut(t, path, "symbolic-ref", "--short", "HEAD") != branch || gitOut(t, path, "status", "--porcelain") != "" {
			t.Fatalf("%s: took %q, not %q, status %q", name, got, path, gitOut(t, path, "status", "--porcelain"))
		}
	}

	gitOut(t, repo, "worktree", "remove", "--force", path)
	elsewhere := filepath.Join(t.TempDir(), "mine")
	gitOut(t, repo, "worktree", "add", "-q", elsewhere, branch)
	fresh := r.afterStop(t)
	fresh.prepare(t, projectWork, first)
	if err := fresh.folders.Prepare(t.Context(), secondWork, workbridgev1.WorkspaceWrite, again, false); err == nil {
		t.Fatal("a branch checked out in another place was taken")
	}
	if gitOut(t, elsewhere, "symbolic-ref", "--short", "HEAD") != branch || gitOut(t, elsewhere, "status", "--porcelain") != "" {
		t.Fatal("the other copy was touched")
	}
}

// The place of an unfinished project is cleared only while nothing but git is in it.
func TestAnUnfinishedProjectWithFilesIsLeftAlone(t *testing.T) {
	r := newProjectRig(t)
	root := filepath.Join(r.home, "Breans")
	plan := filepath.Base(workruntime.PlanBox(root, projectWork).Path)
	staging := filepath.Join(root, ".new-"+plan[strings.LastIndex(plan, "-")+1:])
	if err := os.MkdirAll(filepath.Join(staging, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(staging, "note.txt")
	if err := os.WriteFile(note, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	wish := workbridgev1.ProjectFolder{Name: "Shop"}
	if err := r.folders.Prepare(t.Context(), projectWork, workbridgev1.WorkspaceWrite, wish, false); err == nil {
		t.Fatal("a place with files was used")
	}
	if text, err := os.ReadFile(note); err != nil || string(text) != "mine" {
		t.Fatalf("the file is gone: %v", err)
	}
	if err := os.Remove(note); err != nil {
		t.Fatal(err)
	}
	r.prepare(t, projectWork, wish)
	if got := r.projects(t); !slices.Equal(got, []string{"Shop"}) {
		t.Fatalf("projects %q", got)
	}
}
