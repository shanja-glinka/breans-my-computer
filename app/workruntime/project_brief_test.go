package workruntime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type briefStore struct {
	*memFolders
	choices map[string]string
	peers   []workstate.PeerFolder
}

func (s *briefStore) SaveProjectChoice(_ context.Context, id, path string) error {
	s.choices[id] = path
	return nil
}

func (s *briefStore) ProjectChoice(_ context.Context, id string) (path string, ok bool, err error) {
	path, ok = s.choices[id]
	return path, ok, nil
}

func (s *briefStore) PeerFolders(context.Context, string) ([]workstate.PeerFolder, error) {
	return s.peers, nil
}

type briefInspector struct{}

func (briefInspector) ProjectNameAllowed(name string) bool { return name != ".env" }

func (briefInspector) InspectProject(context.Context, string) (workbridgev1.ProjectBrief, error) {
	return workbridgev1.ProjectBrief{Repo: true, Commits: true}, nil
}

type briefRuns struct {
	calls []string
	facts map[string][]work.RunFact
}

func (r *briefRuns) RunsOf(id string, limit int) ([]work.RunFact, error) {
	r.calls = append(r.calls, id)
	return r.facts[id][:min(limit, len(r.facts[id]))], nil
}

func TestProjectBriefUsesOnlyTheRepositoryOrTheTrialJournal(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	uc, _, rig, folders, fr := folderRequestsRig(t, nil)
	repo := filepath.Join(fr.home, "proj")
	store := &briefStore{memFolders: folders, choices: map[string]string{"trial": filepath.Join(fr.home, "other")}, peers: []workstate.PeerFolder{
		{WorkID: "older", HasIdentity: true, RepoDev: 9, RepoIno: 53},
		{WorkID: "other", HasIdentity: true, RepoDev: 10, RepoIno: 53},
		{WorkID: "trial", HasIdentity: true, RepoDev: 9, RepoIno: 53},
		{WorkID: "new-clone", Path: repo, HasIdentity: true, RepoDev: 9, RepoIno: 54},
	}}
	if err := folders.SetFolder(ctx, "trial", PlanBox(repo, "trial").Path, "write"); err != nil {
		t.Fatal(err)
	}
	tree := strings.Repeat("a", 64)
	runs := &briefRuns{facts: map[string][]work.RunFact{
		"older": {{Kind: "run", Name: "test", Dir: "src", AtMs: 1000, Tree: tree}},
		"trial": {
			{Kind: "look", Name: "test", AtMs: 3000, Page: &work.RunPage{Text: "private"}},
			{Kind: "check", Name: "test", AtMs: 2000, TimedOut: true, Tree: tree},
			{Kind: "run", Name: ".env", AtMs: 1950},
			{Kind: "run", Name: "test", Dir: "/outside", AtMs: 1900},
			{Kind: "run", Name: "lint", Dir: ".", AtMs: 1800, Reason: "no_guard"},
		},
	}}
	uc.WithBox(&projectIdentityGit{ino: 53}).WithProjectBrief("host", store, briefInspector{}, runs)
	req := workstate.FolderRequest{ID: "a", WorkID: "draft", Kind: "project", Path: repo}
	a := uc.serve(ctx, req)
	if a.Project == nil || !slices.Equal(runs.calls, []string{"older", "trial"}) || len(a.Project.Runs) != 4 ||
		!a.Project.Runs[3].OK || a.Project.Runs[3].Dir != "src" || a.Project.Runs[1].OK || a.Project.Runs[2].OK {
		t.Fatalf("repository history: %+v, calls %v", a.Project, runs.calls)
	}
	runs.calls = nil
	req.WorkID, req.Path, req.Trial = "trial", "", true
	if bad := uc.serve(ctx, req); bad.Project != nil {
		t.Fatal("an ordinary folder was mistaken for a trial")
	}
	ref := trialFixture()
	ref.AcceptedTree = strings.Repeat("b", 64)
	rig.st.states["trial"] = work.State{
		Work: work.Work{ID: "trial"}, Trial: ref,
		Items: []work.Item{{ID: "root", SourceMessageID: "request", State: work.ItemDone}},
	}
	trial := uc.serve(ctx, req)
	if trial.Project == nil || trial.Project.Name != "proj" || trial.Project.Key != a.Project.Key || !slices.Equal(runs.calls, []string{"trial"}) ||
		trial.Project.AcceptedTree != ref.AcceptedTree || len(trial.Project.Runs) != 2 || trial.Project.Runs[0].Tree != tree || trial.Project.Runs[0].OK {
		t.Fatalf("trial history: %+v, calls %v", trial.Project, runs.calls)
	}
	req.WorkID = "draft"
	if bad := uc.serve(ctx, req); bad.Reason != FolderNotFound || bad.Project != nil {
		t.Fatal("a temporary choice was allowed to report a trial")
	}
}

func TestProjectBriefKeepsChoicesLocalAndRechecksPaths(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	uc, _, _, folders, fr := folderRequestsRig(t, nil)
	store := &briefStore{memFolders: folders, choices: make(map[string]string)}
	uc.WithProjectBrief("host", store, briefInspector{}, nil)
	repo := filepath.Join(fr.home, "proj")
	req := workstate.FolderRequest{ID: "first", WorkID: "draft", Kind: "project"}
	for path, reason := range map[string]string{
		"": FolderNotFound, fr.home: FolderHome, fr.data: FolderProtected, filepath.Join(fr.home, "missing"): FolderNotFound,
	} {
		req.Path = path
		if a := uc.serve(ctx, req); a.Project != nil || a.Reason != reason || len(store.choices) != 0 {
			t.Fatalf("bad choice: %+v", a)
		}
	}
	outside := filepath.Join(fr.data, "outside")
	if err := os.WriteFile(outside, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	doc := strings.Repeat("x", 6143) + "世界"
	if err := os.WriteFile(filepath.Join(repo, "CLAUDE.md"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	req.Path = repo
	folders.others["draft"] = []string{repo}
	first := uc.serve(ctx, req)
	if first.Project == nil || len(first.Project.Docs) != 1 || first.Project.Docs[0].Name != "CLAUDE.md" ||
		!first.Project.Docs[0].Cut || first.Project.Docs[0].Bytes != int64(len(doc)) ||
		!utf8.ValidString(first.Project.Docs[0].Text) || len(first.Project.Docs[0].Text) != 6143 ||
		store.choices["draft"] != repo || len(folders.paths) != 0 {
		t.Fatalf("choice or bounded document: %+v", first)
	}
	req.ID, req.Path = "retry", ""
	if err := os.Remove(filepath.Join(repo, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	for _, file := range repoDocNames() {
		if err := os.WriteFile(filepath.Join(repo, file), []byte(strings.Repeat("<&>", 3000)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	retry := uc.serve(ctx, req)
	raw, err := json.Marshal(workbridgev1.FolderAnswer{ID: req.ID, WorkID: req.WorkID, Outcome: retry.Outcome, Project: retry.Project})
	if err != nil || retry.Project == nil || retry.Project.Key != first.Project.Key || len(retry.Project.Docs) != 2 ||
		len(raw) > 32<<10 || strings.Contains(string(raw), fr.home) || strings.Contains(string(raw), "private") {
		t.Fatalf("replayed choice: %v, %d bytes, %v", retry.Outcome, len(raw), err)
	}
	if err := os.Rename(repo, repo+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fr.data, repo); err != nil {
		t.Fatal(err)
	}
	if a := uc.serve(ctx, req); a.Project != nil || a.Reason != FolderProtected {
		t.Fatalf("a replaced folder was accepted: %+v", a)
	}
}
