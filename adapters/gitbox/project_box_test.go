package gitbox_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const projectContainer = "project-container"

func projectItem(id, parent, role string) work.Item {
	return work.Item{ID: id, ParentID: parent, Goal: id, Role: role, State: work.ItemRunning, AssigneeID: "p1", Generation: 1}
}

func projectScenario(t *testing.T) (*scen, *workruntime.Workspace, *workapi.Client) {
	t.Helper()
	return projectScenarioWithScope(t, false)
}

func projectScenarioWithScope(t *testing.T, scoped bool) (*scen, *workruntime.Workspace, *workapi.Client) {
	t.Helper()
	a := projectItem("build-a", "group-a", "build")
	b := projectItem("build-b", "group-b", "build")
	review := projectItem("review-a", a.ID, "review")
	review.ReviewOf = a.ID
	s := newScen(t, projectItem("group-a", "", "plan"), projectItem("group-b", "", "plan"), a, b, review,
		projectItem("verify-a", "group-a", "verify"), projectItem("verify-b", "group-b", "verify"))
	s.edit(t, scenWork, func(st *work.State) {
		st.Project = &work.Project{
			Source: "owner-start", Version: 1, Boxes: true,
			Needs:  []work.ProjectNeed{{Source: "owner-a", Origin: "owner", Text: "First request"}, {Source: "owner-b", Origin: "owner", Text: "Second request"}},
			Pages:  []work.ProjectPage{{Root: "group-a", Organizer: "group-a", Numbers: []int{1, 2}, Planned: true}},
			Groups: []work.ProjectGroup{{Board: "group-a", Title: "First delivery", Numbers: []int{1}}, {Board: "group-b", Title: "Second delivery", Numbers: []int{2}}},
		}
		st.Messages = []work.Message{
			{ID: "owner-start", AuthorID: st.Work.OwnerID, ItemID: "group-a", Text: "Start project", Seq: 2},
			{ID: "owner-a", AuthorID: st.Work.OwnerID, ItemID: "group-a", Text: "First request", Seq: 3},
			{ID: "owner-b", AuthorID: st.Work.OwnerID, ItemID: "group-b", Text: "Second request", Seq: 4},
		}
		st.Work.LocalCooperatorID = work.CooperatorID
		st.Work.Roles = []work.RoleSpec{
			{Key: "plan", DevelopmentStep: work.DevelopmentPlan},
			{Key: "build", DevelopmentStep: work.DevelopmentBuild, ReviewBy: "review"},
			{Key: "review"},
			{Key: "verify", DevelopmentStep: work.DevelopmentVerify},
		}
		st.Work.Participants[0].RoleGrants = []work.RoleGrant{
			{Key: "build", Workspace: workbridgev1.WorkspaceWrite},
			{Key: "review", Workspace: workbridgev1.WorkspaceRead},
			{Key: "verify", Workspace: workbridgev1.WorkspaceRead},
		}
		for _, item := range st.Items {
			st.Attempts = append(st.Attempts, work.Attempt{
				ID: "attempt-" + item.ID, ItemID: item.ID, ExecutionRequestID: item.ID, Outcome: work.OutcomeOpen,
				Generation: item.Generation, ParticipantID: item.AssigneeID,
				Snapshot: work.Snapshot{ConfigRevision: st.Work.ConfigRevision, Schema: true, Role: item.Role, Development: scoped},
			})
		}
	})
	if err := s.store.SetCoop(t.Context(), scenWork); err != nil {
		t.Fatal(err)
	}
	if err := s.store.SetContainerID(t.Context(), scenWork, projectContainer); err != nil {
		t.Fatal(err)
	}
	if err := s.uc.EnsureRecorded(t.Context(), scenWork); err != nil {
		t.Fatal(err)
	}
	workspace := projectWorkspace(s)
	// This repository belongs to the test. Its automatic merge commit must use this configured identity.
	git(t, s.repo, "config", "user.name", "Fixture Owner")
	git(t, s.repo, "config", "user.email", "owner@example.com")
	socketDir, err := os.MkdirTemp("", "pbox-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "work.sock")
	server, err := workapi.Listen(t.Context(), socket, workapi.Deps{
		Commands: workruntime.NewCommand(s.store), Registrar: workruntime.NewRegisterWork(s.store), States: s.store,
		Catalog: s.store, Workspaces: workspace, ParticipantSkills: workruntime.NewSkills(s.store),
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-served; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("work socket shutdown: %v", err)
		}
	})
	return s, workspace, workapi.NewClient(socket, 10*time.Second)
}

func projectWorkspace(s *scen) *workruntime.Workspace {
	return workruntime.NewWorkspace(s.store, workruntime.FolderPolicy{UID: os.Getuid()}).WithGate(s.uc).
		WithProjectBoxes(s.store, s.uc, s.g)
}

func projectBinding(item string) workskillv1.Binding {
	return workskillv1.Binding{
		Ref:           workskillv1.AttemptRef{WorkID: scenWork, ExecutionRequestID: item},
		HostAttemptID: "host-" + item, HostFence: "1", HostGeneration: 1,
	}
}

func openProject(t *testing.T, client *workapi.Client, item string, expectProject bool) workskillv1.Binding {
	t.Helper()
	binding := projectBinding(item)
	opened, err := client.OpenProjectParticipant(t.Context(), binding, workskillv1.CatalogVersionV1, workskillv1.SkillNamesV1())
	if err != nil || opened.ProjectWorkspace != expectProject {
		t.Fatalf("open %s: %+v, %v", item, opened, err)
	}
	return binding
}

func projectPath(t *testing.T, client *workapi.Client, binding workskillv1.Binding, mode string) string {
	t.Helper()
	folder, err := client.ProjectWorkspace(t.Context(), projectContainer, binding, mode)
	if err != nil || folder.RealPath == "" || folder.Mode != mode {
		t.Fatalf("workspace %s: %+v, %v", binding.Ref.ExecutionRequestID, folder, err)
	}
	return folder.RealPath
}

func projectRefusal(t *testing.T, client *workapi.Client, binding workskillv1.Binding, mode, reason string) {
	t.Helper()
	got, err := client.ProjectWorkspace(t.Context(), projectContainer, binding, mode)
	var remote *workapi.RemoteError
	if got != (workv1.WorkspaceAnswer{}) || !errors.As(err, &remote) || remote.Code != workapi.CodeWorkspaceUnusable ||
		remote.Message != "the work folder is refused: "+reason {
		t.Fatalf("workspace %s: got %+v and %v, want %s", binding.Ref.ExecutionRequestID, got, err, reason)
	}
}

func commitProjectFile(t *testing.T, dir, file, contents string) string {
	t.Helper()
	writeFile(t, filepath.Join(dir, file), contents, 0o600)
	git(t, dir, "add", file)
	git(t, dir, "commit", "-qm", "Update project fixture")
	return git(t, dir, "rev-parse", "HEAD")
}

func TestProjectWorkspaceIsolatesBuildsAndComposesTheirCommitsForVerification(t *testing.T) {
	s, _, client := projectScenario(t)
	ownerHead := git(t, s.repo, "rev-parse", "HEAD")
	legacy := projectBinding("build-a")
	legacy.HostAttemptID = "old-host-attempt"
	if _, err := client.OpenParticipant(t.Context(), legacy, workskillv1.CatalogVersionV1, workskillv1.SkillNamesV1()); err == nil {
		t.Fatal("an old host opened a project attempt without workspace support")
	}
	buildA := openProject(t, client, "build-a", true)
	buildB := openProject(t, client, "build-b", true)
	a := projectPath(t, client, buildA, workbridgev1.WorkspaceWrite)
	b := projectPath(t, client, buildB, workbridgev1.WorkspaceWrite)
	if a == b || a == s.box || b == s.box || a == s.repo || b == s.repo {
		t.Fatal("independent build attempts do not have isolated worktrees")
	}
	first := commitProjectFile(t, a, "first.txt", "first")
	second := commitProjectFile(t, b, "second.txt", "second")
	if _, err := os.Stat(filepath.Join(b, "first.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("first output leaked into second workspace: %v", err)
	}
	review := openProject(t, client, "review-a", true)
	if got := projectPath(t, client, review, workbridgev1.WorkspaceRead); got != a {
		t.Fatalf("review got %q; want build workspace %q", got, a)
	}
	projectRefusal(t, client, review, workbridgev1.WorkspaceWrite, "project_workspace_mode_refused")
	if got, err := projectWorkspace(s).Execute(t.Context(), workruntime.WorkspaceRequest{
		ContainerID: projectContainer, Project: &buildA, Mode: workbridgev1.WorkspaceWrite,
	}); err != nil || got.RealPath != a {
		t.Fatalf("reopen of registered child changed the workspace: %+v %v", got, err)
	}
	verifyA := openProject(t, client, "verify-a", true)
	verifyB := openProject(t, client, "verify-b", true)
	if got := projectPath(t, client, verifyA, workbridgev1.WorkspaceRead); got != s.box {
		t.Fatalf("verifier got %q; want Work box %q", got, s.box)
	}
	if got := projectPath(t, client, verifyB, workbridgev1.WorkspaceRead); got != s.box {
		t.Fatalf("second verifier got %q; want Work box %q", got, s.box)
	}
	head := git(t, s.box, "rev-parse", "HEAD")
	if parents := git(t, s.box, "show", "-s", "--format=%P", "HEAD"); parents != first+" "+second {
		t.Fatalf("composition discarded a parent commit: %q", parents)
	}
	if got := git(t, s.box, "show", "-s", "--format=%an <%ae> %cn <%ce>", "HEAD"); got != "Fixture Owner <owner@example.com> Fixture Owner <owner@example.com>" {
		t.Fatalf("composition did not use configured human identity: %q", got)
	}
	if got := git(t, s.box, "show", "HEAD:first.txt"); got != "first" {
		t.Fatalf("first result absent from composed tree: %q", got)
	}
	if got := git(t, s.box, "show", "HEAD:second.txt"); got != "second" {
		t.Fatalf("second result absent from composed tree: %q", got)
	}
	_ = projectPath(t, client, verifyB, workbridgev1.WorkspaceRead)
	if got := git(t, s.box, "rev-parse", "HEAD"); got != head {
		t.Fatalf("retry advanced the Work box again: %s", got)
	}
	if got := git(t, s.repo, "rev-parse", "HEAD"); got != ownerHead || git(t, s.repo, "status", "--porcelain") != "" {
		t.Fatal("composition changed the owner's checkout")
	}
}

func TestProjectWorkspaceRefusesDirtyConflictingStaleAndUnboundWork(t *testing.T) {
	s, _, client := projectScenario(t)
	build := openProject(t, client, "build-a", true)
	verify := openProject(t, client, "verify-a", true)
	path := projectPath(t, client, build, workbridgev1.WorkspaceWrite)
	writeFile(t, filepath.Join(path, "a.txt"), "uncommitted", 0o600)
	projectRefusal(t, client, verify, workbridgev1.WorkspaceRead, "project_box_dirty")
	commitProjectFile(t, path, "a.txt", "child version")
	head := commitProjectFile(t, s.box, "a.txt", "different Work version")
	projectRefusal(t, client, verify, workbridgev1.WorkspaceRead, "project_box_conflict")
	if git(t, s.box, "rev-parse", "HEAD") != head || git(t, s.box, "status", "--porcelain") != "" || git(t, s.box, "show", "HEAD:a.txt") != "different Work version" {
		t.Fatal("the failed composition changed the Work box")
	}
	if err := client.CloseParticipant(t.Context(), build); err != nil {
		t.Fatal(err)
	}
	projectRefusal(t, client, build, workbridgev1.WorkspaceWrite, "project_attempt_unavailable")
	buildB := openProject(t, client, "build-b", true)
	if err := s.store.SetFolder(t.Context(), scenWork, s.repo, workbridgev1.WorkspaceWrite); err != nil {
		t.Fatal(err)
	}
	projectRefusal(t, client, buildB, workbridgev1.WorkspaceWrite, "project_requires_work_box")
	if err := s.store.SetFolder(t.Context(), scenWork, s.box, workbridgev1.WorkspaceWrite); err != nil {
		t.Fatal(err)
	}
	s.edit(t, scenWork, func(st *work.State) { st.Project.Boxes = false })
	projectRefusal(t, client, buildB, workbridgev1.WorkspaceWrite, "project_attempt_unavailable")
	_ = openProject(t, client, "group-b", false)
	if got, err := client.Workspace(t.Context(), projectContainer); err != nil || got.RealPath != s.box {
		t.Fatalf("ordinary Work workspace changed: %+v %v", got, err)
	}
}

type projectCheck struct {
	seen []string
}

func (c *projectCheck) Run(_ context.Context, dir string, _ workrole.Tool, _ map[string]string, _ time.Duration) (workruntime.ToolRun, error) {
	c.seen = append(c.seen, dir)
	if text, err := os.ReadFile(filepath.Join(dir, "validated.txt")); err != nil || string(text) != "checked data" {
		return workruntime.ToolRun{ExitCode: 1}, nil
	}
	return workruntime.ToolRun{}, nil
}

func TestProjectWorkspaceBatchChecksAndAcceptanceReadTheSameTree(t *testing.T) {
	s, workspace, client := projectScenario(t)
	build := openProject(t, client, "build-a", true)
	child := projectPath(t, client, build, workbridgev1.WorkspaceWrite)
	commitProjectFile(t, child, "validated.txt", "checked data")
	if err := s.store.SetHandoff(t.Context(), scenWork); err != nil {
		t.Fatal(err)
	}
	s.edit(t, scenWork, func(st *work.State) {
		for i := range st.Work.Roles {
			if key := st.Work.Roles[i].Key; key == "build" || key == "verify" {
				st.Work.Roles[i].BatchCheck = true
			}
		}
		for i := range st.Items {
			if st.Items[i].ID == "build-a" {
				st.Items[i].AcceptedSeq, st.Items[i].State = 3, work.ItemSubmitted
			}
		}
	})
	tool := workrole.Tool{Name: "test_tree", Purpose: "Check the project result", WhenToUse: "At acceptance", Command: "/bin/true", ChecksBatch: true}
	if err := s.store.ReplaceRoleTools(t.Context(), scenWork, map[string][]workrole.Tool{"build": {tool}, "verify": {tool}}); err != nil {
		t.Fatal(err)
	}
	exec := &projectCheck{}
	checks := workruntime.NewBatchChecks(s.store, s.store, s.store, s.store, exec, s.g, fixedClock{}, t.TempDir()).WithProjectWorkspace(workspace)
	if n, err := checks.Execute(t.Context(), scenWork); err != nil || n != 1 || len(exec.seen) != 1 || exec.seen[0] != child {
		t.Fatalf("child checks ran %d times in %v: %v", n, exec.seen, err)
	}
	marked := s.state(t).BatchMarks
	if len(marked) != 1 || marked[0].Outcome != work.BatchPassed {
		t.Fatalf("child check did not pass: %+v", marked)
	}
	if d, fixed := checks.AcceptanceTree(t.Context(), scenWork, "build-a"); !fixed || d != marked[0].Digest {
		t.Fatalf("build acceptance digest %q, fixed=%v, want %q", d, fixed, marked[0].Digest)
	}
	verify := openProject(t, client, "verify-a", true)
	_ = projectPath(t, client, verify, workbridgev1.WorkspaceRead)
	s.edit(t, scenWork, func(st *work.State) {
		for i := range st.Items {
			if st.Items[i].ID == "build-a" {
				st.Items[i].State = work.ItemDone
			}
			if st.Items[i].ID == "verify-a" {
				st.Items[i].AcceptedSeq, st.Items[i].State = 10, work.ItemSubmitted
			}
		}
		for i := range st.Attempts {
			a := &st.Attempts[i]
			if a.ItemID == "verify-a" {
				a.Outcome = work.OutcomeSubmitted
				a.Result = &work.Result{ItemID: a.ItemID, AttemptID: a.ID, SubmittedBy: a.ParticipantID, Text: "Verified the composed tree", Evidence: []string{"verified", "test_tree passed"}}
			}
		}
	})
	if n, err := checks.Execute(t.Context(), scenWork); err != nil || n != 1 || len(exec.seen) != 2 || exec.seen[1] != s.box {
		t.Fatalf("composed verification ran %d times in %v: %v", n, exec.seen, err)
	}
	if d, fixed := checks.AcceptanceTree(t.Context(), scenWork, "verify-a"); !fixed || len(s.state(t).BatchMarks) != 2 || d != s.state(t).BatchMarks[1].Digest {
		t.Fatalf("composed acceptance digest %q, fixed=%v, marks %+v", d, fixed, s.state(t).BatchMarks)
	}
	commitProjectFile(t, s.box, "unexpected.txt", "the verifier did not see this")
	if d, fixed := checks.AcceptanceTree(t.Context(), scenWork, "verify-a"); !fixed || d != "" {
		t.Fatalf("acceptance trusted verification of a different version: digest %q, fixed=%v", d, fixed)
	}
}

func TestProjectWorkspaceDoesNotAdoptAnUnknownDirectory(t *testing.T) {
	g, repo, parent := resourceRig(t)
	key := strings.Repeat("a", 64)
	unknown := filepath.Join(filepath.Dir(parent), "project-"+key)
	if err := os.Mkdir(unknown, 0o700); err != nil {
		t.Fatal(err)
	}
	saved := filepath.Join(unknown, "keep.txt")
	writeFile(t, saved, "do not touch", 0o600)
	if _, err := g.ProjectBox(t.Context(), parent, key, true); err == nil {
		t.Fatal("an unrelated directory passed the worktree ownership check")
	}
	if got, err := os.ReadFile(saved); err != nil || string(got) != "do not touch" {
		t.Fatalf("the unrelated directory changed: %q, %v", got, err)
	}
	if got := git(t, repo, "branch", "--list", "breans-project/*"); got != "" {
		t.Fatalf("created a branch for an unrelated directory: %q", got)
	}
	key = strings.Repeat("b", 64)
	registered, err := g.ProjectBox(t.Context(), parent, key, true)
	if err != nil {
		t.Fatal(err)
	}
	pointer, err := os.ReadFile(filepath.Join(registered, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(registered, registered+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(registered, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(registered, ".git"), string(pointer), 0o600)
	if _, err := g.ProjectBox(t.Context(), parent, key, true); err == nil {
		t.Fatal("an unrelated replacement with the same Git pointer was adopted")
	}
}
