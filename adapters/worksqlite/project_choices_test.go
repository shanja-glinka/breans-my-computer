package worksqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/projectkit"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

func TestProjectChoiceMigrationAndExpiryAcrossRestarts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	closeStore(t, store)
	path := filepath.Join(dir, "work.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	_, downgrade := db.ExecContext(ctx, dropFileTranscriptsSQL+"DROP TABLE work_team_trials; DROP TABLE project_choices; PRAGMA user_version=83")
	if err := db.Close(); err != nil || downgrade != nil {
		t.Fatalf("version 83: %v, %v", downgrade, err)
	}
	store = openStore(t, dir)
	if schemaVersionOf(t, path+".v83.bak") != 83 || schemaVersionOf(t, path) != newestVersion {
		t.Fatal("upgrade did not keep a backup of the old database")
	}
	if _, err := store.Load(ctx, workID); err != nil {
		t.Fatal(err)
	}
	first, second := t.TempDir(), t.TempDir()
	for _, name := range []string{first, second} {
		if err := store.SaveProjectChoice(ctx, "draft", name); err != nil {
			t.Fatal(err)
		}
	}
	closeStore(t, store)
	clock := testClock()
	clock.at = clock.at.Add(8 * 24 * time.Hour)
	store, err = worksqlite.Open(ctx, dir, &clock)
	if err != nil {
		t.Fatal(err)
	}
	if got, found, err := store.ProjectChoice(ctx, "draft"); err != nil || !found || got != second {
		t.Fatalf("latest choice at eight days: %q, %t, %v", got, found, err)
	}
	clock.at = clock.at.Add(time.Millisecond)
	if err := store.SaveProjectChoice(ctx, "next", first); err != nil {
		t.Fatal(err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	if _, found, err := store.ProjectChoice(ctx, "draft"); err != nil || found {
		t.Fatal("an expired row was still present after the next choice")
	}
	if got, found, err := store.ProjectChoice(ctx, "next"); err != nil || !found || got != first {
		t.Fatal("the current choice disappeared with the expired one")
	}
}

type projectChoiceLink struct {
	request workstate.FolderRequest
	answers []workstate.FolderAnswer
}

func (l *projectChoiceLink) PollFolders(context.Context, int) (workstate.FolderPoll, error) {
	return workstate.FolderPoll{Requests: []workstate.FolderRequest{l.request}}, nil
}

func (l *projectChoiceLink) AnswerFolder(_ context.Context, a workstate.FolderAnswer) error {
	l.answers = append(l.answers, a)
	return nil
}

func TestProjectChoiceLeavesTheRepositoryFreeForTwoWorks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(home, "shop")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "GIT_TERMINAL_PROMPT=0"}
	git := gitbox.New(env)
	if err := git.InitProject(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module shop\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	kit := &projectkit.Kit{
		Env: env,
		Git: func(ctx context.Context, _ string, folder string, args ...string) (string, error) {
			return git.InCopy(ctx, folder, args...)
		},
	}
	policy := workruntime.FolderPolicy{Home: home, UID: os.Getuid()}
	const draft = "00112233-4455-4677-8899-aabbccddeeff"
	link := &projectChoiceLink{request: workstate.FolderRequest{ID: "choice", WorkID: draft, Kind: "project", Path: repo}}
	uc := workruntime.NewFolderRequests(link, store, store, policy, nil).WithBox(git).WithStack(kit.InspectStack).
		WithProjectBrief("host", store, kit, nil)
	if out, err := uc.Execute(ctx); err != nil || out.Served != 1 || out.Remote != nil || len(link.answers) != 1 {
		t.Fatalf("choice: %+v, %v", out, err)
	}
	p := link.answers[0].Project
	if p == nil || p.Name != "shop" || !p.Repo || !p.Commits || !p.Uncommitted || p.Stack == nil || !slices.Contains(p.Stack.Names, "go") {
		t.Fatalf("project facts: %+v, refusal %q", p, link.answers[0].Reason)
	}
	if _, _, found, err := store.Folder(ctx, draft); err != nil || found {
		t.Fatal("the team request was bound to the project")
	}
	projects := workruntime.NewProjectFolders(store, store, store, policy, git, link, slog.New(slog.DiscardHandler)).WithProjectChoices(store)
	for _, id := range []string{"11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"} {
		if err := projects.Prepare(ctx, id, "write", workbridgev1.ProjectFolder{SameAsWorkID: draft}, false); err != nil {
			t.Fatal(err)
		}
		path, _, found, err := store.Folder(ctx, id)
		if err != nil || !found || path != workruntime.PlanBox(repo, id).Path {
			t.Fatalf("missing copy for %s: %v", id, err)
		}
		if _, err := os.Stat(filepath.Join(path, "go.mod")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the copy for %s included an uncommitted file: %v", id, err)
		}
		choice := link.answers[len(link.answers)-1].Folder
		if choice == nil || choice.RepositoryKey != p.Key {
			t.Fatal("the project and its copies have different repository keys")
		}
	}
}
