package gitbox_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestProjectParallelWorks(t *testing.T) {
	for _, parallel := range []int{2, 3} {
		t.Run(fmt.Sprint(parallel), func(t *testing.T) {
			testProjectParallelWorks(t, parallel)
		})
	}
}

func testProjectParallelWorks(t *testing.T, parallel int) {
	gitbox, repo, first := resourceRig(t)
	base := git(t, repo, "rev-parse", "HEAD")
	dir := filepath.Join(t.TempDir(), "data")
	var store *worksqlite.Store
	reopen := func() {
		t.Helper()
		if store != nil {
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
		}
		var err error
		store, err = worksqlite.Open(t.Context(), dir, fixedClock{})
		if err != nil {
			t.Fatal(err)
		}
	}
	reopen()
	t.Cleanup(func() {
		if store != nil {
			_ = store.Close()
		}
	})
	s := &scen{g: gitbox, store: store, repo: repo, box: first}
	ids := &seqIDs{}
	resources := workruntime.NewBoxResources(store, gitbox, ids, fixedClock{}, nil)
	names, boxes, paths := []string{}, []string{}, []string{"a.txt", "a.txt", "independent.txt"}
	for i := range parallel {
		id := fmt.Sprintf("work-%d", i)
		box := first
		if i > 0 {
			box = filepath.Join(filepath.Dir(first), id)
			if err := os.Mkdir(box, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := gitbox.AddWorktree(t.Context(), repo, box, "box/"+id); err != nil {
				t.Fatal(err)
			}
		}
		names, boxes = append(names, id), append(boxes, box)
		seedParallelProject(t, s, id, box, paths[i])
		if err := resources.EnsureRecorded(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	schedule := func() *workruntime.Schedule {
		return workruntime.NewSchedule(store, ids).WithClock(fixedClock{}).WithBridgeGrants(parallelProjectGrants{store})
	}
	scheduler := schedule()
	var wg sync.WaitGroup
	errs := make(chan error, parallel)
	begin := make(chan struct{})
	for _, id := range names {
		wg.Go(func() {
			<-begin
			_, err := scheduler.Execute(ctx, workruntime.ScheduleRequest{WorkID: id, Origin: threadcore.OriginSystem})
			errs <- err
		})
	}
	close(begin)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	load := func(id string) work.State {
		t.Helper()
		state, err := store.Load(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	winner, waiting, winnerPath := "", "", ""
	for i, id := range names {
		state := load(id)
		item, _ := state.Item("build")
		if item.State == work.ItemRunning {
			if i < 2 {
				if winner != "" {
					t.Fatal("two overlapping attempts reserved a write scope concurrently")
				}
				winner = id
			}
			dir := parallelWorkspace(t, store, resources, s, id, state)
			writeFile(t, filepath.Join(dir, paths[i]), id, 0o600)
			if i < 2 {
				winnerPath = filepath.Join(dir, paths[i])
			}
			if dir == boxes[i] || git(t, boxes[i], "status", "--porcelain") != "" {
				t.Fatal("the active role wrote outside its child Git worktree")
			}
			continue
		}
		if i == 2 || waiting != "" || item.State != work.ItemWaiting || item.WaitReason != work.WaitProjectPaths || item.WaitDetail == "" {
			t.Fatalf("unexpected state of %s: %s (%s) %s", id, item.State, item.WaitReason, item.WaitDetail)
		}
		summary, _ := state.ProjectPortfolio()
		if summary.Blocked != 1 || summary.NeedsOwner != 0 || summary.Facts[0].Blocker != string(work.WaitProjectPaths) {
			t.Fatalf("scope wait missing from the project's facts: %+v", summary)
		}
		waiting = id
	}
	if winner == "" || waiting == "" {
		t.Fatal("expected one overlapping writer and one waiting task")
	}
	const refinedGoal = "Preserve the existing route and check the response after the edit"
	_, updated, err := store.Apply(ctx, waiting, "refine", "refine", func(state work.State) (work.State, []work.Event, []work.Outgoing, error) {
		item, _ := state.Item("build")
		return state.Retask(work.RetaskInput{
			CommandRef: "refine", Origin: threadcore.OriginAgent, ActorID: work.CooperatorID,
			ItemID: item.ID, ExpectedRevision: item.Revision, Goal: refinedGoal,
		})
	})
	item, _ := updated.Item("build")
	if err != nil || item.Goal != refinedGoal || item.WaitReason != work.WaitProjectPaths || !slices.Equal(updated.ProjectBuildFiles("build"), []string{"a.txt"}) {
		t.Fatalf("cooperator refinement lost the wait or approved scope: %+v, %v", item, err)
	}
	before := load(waiting).Project.AlertVersion
	if parallel == 2 {
		// The prior schema has plans and running attempts, with no materialized path reservations.
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		store = nil
		db, err := sql.Open("sqlite3", filepath.Join(dir, "work.db"))
		if err != nil {
			t.Fatal(err)
		}
		_, migrateErr := db.ExecContext(ctx, `DROP TABLE file_transcripts; ALTER TABLE message_files DROP COLUMN voice_duration_ms; ALTER TABLE message_files DROP COLUMN voice_own;
			DROP TABLE work_team_trials; DROP TABLE project_choices;
			ALTER TABLE work_resource DROP COLUMN result; DROP TABLE work_participant_names;
			ALTER TABLE items DROP COLUMN retried_generation; ALTER TABLE items DROP COLUMN retried_seq;
			ALTER TABLE items DROP COLUMN cooperator_retried; ALTER TABLE attempt_snapshots DROP COLUMN pressure_from;
			ALTER TABLE results DROP COLUMN to_person; ALTER TABLE role_tools DROP COLUMN foreign_command;
			ALTER TABLE works DROP COLUMN engineer; ALTER TABLE items DROP COLUMN replaces; ALTER TABLE attempt_snapshots DROP COLUMN project_read;
			ALTER TABLE role_tool_calls DROP COLUMN external; ALTER TABLE items DROP COLUMN merge_of; ALTER TABLE items DROP COLUMN merge_pin; DROP INDEX project_condition_scope; ALTER TABLE work_creations DROP COLUMN project_source; ALTER TABLE works DROP COLUMN project_memory; ALTER TABLE work_decisions DROP COLUMN kind; ALTER TABLE work_decisions DROP COLUMN condition_key; ALTER TABLE work_decisions DROP COLUMN basis; ALTER TABLE work_decisions DROP COLUMN quote; ALTER TABLE work_decisions DROP COLUMN source_work_id; ALTER TABLE work_decisions DROP COLUMN source_title; ALTER TABLE work_decisions DROP COLUMN owner_id; ALTER TABLE work_decisions DROP COLUMN roots; ALTER TABLE work_decisions DROP COLUMN removed_by; ALTER TABLE items DROP COLUMN part_return;
			ALTER TABLE attempts DROP COLUMN idle_limit; ALTER TABLE attempts DROP COLUMN reconciled_outcome;
			DROP TABLE work_project_path_reservations; PRAGMA user_version=73`)
		if closeErr := db.Close(); migrateErr != nil || closeErr != nil {
			t.Fatalf("restore fixture schema: %v / %v", migrateErr, closeErr)
		}
	}
	reopen()
	scheduler = schedule()
	run := func(id string) {
		t.Helper()
		if _, err := scheduler.Execute(ctx, workruntime.ScheduleRequest{WorkID: id, Origin: threadcore.OriginSystem}); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		run(waiting)
		st := load(waiting)
		item, _ := st.Item("build")
		if item.WaitReason != work.WaitProjectPaths || st.Project.AlertVersion != before || len(st.Exchanges) != 0 {
			t.Fatalf("waiting or its one notification changed after retry: %+v", item)
		}
	}
	notice := load(waiting)
	var signals, coordination int
	for _, signal := range notice.Signals {
		if signal.Kind == work.SignalProjectPathWait && signal.To == work.CooperatorID && signal.ItemID == "build" {
			signals++
		}
	}
	for _, attempt := range notice.Attempts {
		if attempt.ParticipantID == work.CooperatorID && strings.Contains(attempt.Snapshot.Context, "signal project_paths") &&
			strings.Contains(attempt.Snapshot.Context, "item [build]") &&
			strings.Contains(attempt.Snapshot.Context, "project_path_peers") &&
			strings.Contains(attempt.Snapshot.Context, "message_work request with this itemId") {
			coordination++
		}
	}
	if signals != 1 || coordination != 1 {
		t.Fatalf("want one local path signal and cooperator turn, got %d and %d", signals, coordination)
	}
	_, revised, err := store.Apply(ctx, winner, "revise", "revise", func(state work.State) (work.State, []work.Event, []work.Outgoing, error) {
		config := state.Work
		config.ConfigRevision = "r2"
		config.Roles = slices.Clone(config.Roles)
		for i := range config.Roles {
			config.Roles[i].DevelopmentStep = ""
		}
		return state.Reconfigure(work.ReconfigureInput{CommandRef: "revise", Origin: threadcore.OriginHuman, Work: config})
	})
	if err != nil || revised.Work.ConfigRevision != "r2" || len(revised.ProjectOccupiedPaths()) != 0 {
		t.Fatalf("fixture role revision did not retire the board projection: %v", err)
	}
	reopen()
	scheduler = schedule()
	run(waiting)
	if item, _ := load(waiting).Item("build"); item.WaitReason != work.WaitProjectPaths {
		t.Fatal("revision dropped an unresolved attempt's frozen paths")
	}
	_, stopping, err := store.Apply(ctx, winner, "stop", "stop", func(state work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return state.StopWork(work.StopWorkInput{CommandRef: "stop", Origin: threadcore.OriginHuman, ActorID: state.Work.OwnerID})
	})
	if err != nil {
		t.Fatal(err)
	}
	run(waiting)
	if item, _ := load(waiting).Item("build"); item.WaitReason != work.WaitProjectPaths {
		t.Fatal("stop request released the scope before cancellation was confirmed")
	}
	stoppedIndex := slices.IndexFunc(stopping.Attempts, func(a work.Attempt) bool { return a.ItemID == "build" })
	if stoppedIndex < 0 {
		t.Fatal("stopping Work lost its build attempt")
	}
	execution := stopping.Attempts[stoppedIndex].ExecutionRequestID
	if parallel == 3 {
		_, _, err = store.Apply(ctx, winner, "unknown", "unknown", func(state work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return state.FailAttempt(work.FailAttemptInput{
				CommandRef: "unknown", Origin: threadcore.OriginSystem, ExecutionRequestID: execution,
				Outcome: work.OutcomeUnknownEffect, Reason: "the host did not confirm cancellation",
			})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	_, _, err = store.Apply(ctx, winner, "cancelled", "cancelled", func(state work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return state.ConfirmStopped(work.ConfirmStoppedInput{
			CommandRef: "cancelled", Origin: threadcore.OriginSystem, ExecutionRequestID: execution,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	run(waiting)
	if parallel == 3 {
		if item, _ := load(waiting).Item("build"); item.WaitReason != work.WaitProjectPaths {
			t.Fatal("late cancellation released paths with an unresolved effect")
		}
		_, _, err = store.Apply(ctx, winner, "reconcile", "reconcile", func(state work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return state.Reconcile(work.ReconcileInput{
				CommandRef: "reconcile", Origin: threadcore.OriginHuman, ItemID: "build", ExecutionRequestID: execution,
				ActorID: state.Work.OwnerID, Finding: work.FindingNotHappened,
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		run(waiting)
	}
	resumed := load(waiting)
	if item, _ := resumed.Item("build"); item.State != work.ItemRunning || item.WaitReason != "" || item.Goal != refinedGoal {
		t.Fatalf("waiting Work did not resume: %+v", item)
	}
	for _, attempt := range resumed.Attempts {
		if attempt.ItemID == "build" && (!strings.Contains(attempt.Snapshot.Context, refinedGoal) ||
			!strings.Contains(attempt.Snapshot.Context, "Accepted plan for this part") ||
			!strings.Contains(attempt.Snapshot.Context, "check result")) {
			t.Fatal("resumed build did not keep its approved check alongside the refined goal")
		}
	}
	resources = workruntime.NewBoxResources(store, gitbox, ids, fixedClock{}, nil)
	got := parallelWorkspace(t, store, resources, s, waiting, resumed)
	if data, err := os.ReadFile(filepath.Join(got, "a.txt")); err != nil || string(data) != "a" {
		t.Fatalf("new writer inherited a neighbour's unsubmitted files: %q, %v", data, err)
	}
	if data, err := os.ReadFile(winnerPath); err != nil || string(data) != winner {
		t.Fatalf("the old Work lost its unsubmitted change: %q, %v", data, err)
	}
	if git(t, repo, "rev-parse", "HEAD") != base || git(t, repo, "status", "--porcelain") != "" {
		t.Fatal("parallel Works touched the owner's checkout")
	}
	t.Logf("works=%d overlapping_writer=%s resumed=%s independent=%t reopened=true original_checkout_unchanged=true",
		parallel, winner, waiting, parallel == 3)
}

func seedParallelProject(t *testing.T, s *scen, id, box, path string) {
	t.Helper()
	s.seed(t, id, box,
		work.Item{ID: "board", State: work.ItemWaiting, Goal: "Deliver", AssigneeID: work.CooperatorID, WaitReason: work.WaitDependency, DependsOn: []string{"plan", "build"}},
		work.Item{ID: "plan", ParentID: "board", State: work.ItemDone, Goal: "Plan", Role: "plan", AssigneeID: "p1", AuthorID: work.CooperatorID},
		work.Item{ID: "build", ParentID: "board", State: work.ItemAccepted, Goal: "Build and test", Role: "build", QueueRole: "build", AuthorID: work.CooperatorID, After: []string{"plan"}, AcceptedSeq: 5},
	)
	s.edit(t, id, func(st *work.State) {
		st.Work.RepresentativeID = "lead"
		st.Work.Limits.MaxReviewRounds = 2
		st.Work.Participants[0].Roles = []string{"plan", "build"}
		st.Work.Participants[0].DefaultRole = "build"
		st.Work.Participants[0].RoleGrants = []work.RoleGrant{{Key: "build", Workspace: "write"}}
		st.Work.Participants = append(st.Work.Participants,
			work.Participant{ID: "lead", AgentID: "agent-lead"},
			work.Participant{ID: "review", AgentID: "agent-review", Roles: []string{"review"}, DefaultRole: "review"},
			work.Participant{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator},
		)
		st.Work.Roles = []work.RoleSpec{
			{Key: "plan", DevelopmentStep: work.DevelopmentPlan},
			{Key: "build", DevelopmentStep: work.DevelopmentBuild, ReviewBy: "review"},
			{Key: "verify", DevelopmentStep: work.DevelopmentVerify},
			{Key: "review"},
		}
		st.Items[2].AssigneeID = ""
		st.Attempts = []work.Attempt{{
			ID: "plan-attempt", ItemID: "plan", ExecutionRequestID: id + "-plan-exec", ParticipantID: "p1", Outcome: work.OutcomeSubmitted,
			Result: &work.Result{
				ItemID: "plan", AttemptID: "plan-attempt", SubmittedBy: "p1", Text: "Plan approved",
				Evidence: []string{"plan", fmt.Sprintf(`{"goal":"Deliver","files":[%q],"check":"check result"}`, path)},
			},
		}}
		st.Project = &work.Project{
			Source: "input", Version: 1, Boxes: true, Continuous: true,
			Needs:  []work.ProjectNeed{{Source: "input", Origin: st.Work.OwnerID, Text: "Deliver"}},
			Pages:  []work.ProjectPage{{Root: "board", Organizer: "board", Numbers: []int{1}, Planned: true}},
			Groups: []work.ProjectGroup{{Board: "board", Title: "Delivery", Numbers: []int{1}}},
		}
		st.Messages = []work.Message{{ID: "input", ItemID: "board", Seq: 1, AuthorID: st.Work.OwnerID, Text: "Deliver"}}
	})
	if err := s.store.SetCoop(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	state, err := s.store.Load(t.Context(), id)
	if err != nil || !slices.Equal(state.ProjectBuildFiles("build"), []string{path}) {
		t.Fatalf("fixture is missing its approved paths: %v, %v", state.ProjectBuildFiles("build"), err)
	}
}

type parallelProjectGrants struct{ store *worksqlite.Store }

func (g parallelProjectGrants) BridgeGrant(ctx context.Context, w work.Work) (workleasev1.RouteGrant, bool, error) {
	container := "container-" + w.ID
	if err := g.store.SetContainerID(ctx, w.ID, container); err != nil {
		return workleasev1.RouteGrant{}, false, err
	}
	return workleasev1.RouteGrant{
		Scope: workleasev1.WorkScope{
			OwnerID: w.OwnerID, WorkID: w.ID, ContainerID: container,
			ConversationID: "conversation-" + w.ID, BindingEpoch: 1, RouteEpoch: 1,
		},
		Route: workleasev1.RouteBridge, FirstCounter: 1, LastCounter: 10000, Proof: "fixture-proof",
	}, true, nil
}

func parallelWorkspace(t *testing.T, store *worksqlite.Store, resources *workruntime.BoxResources, s *scen, id string, state work.State) string {
	t.Helper()
	index := slices.IndexFunc(state.Attempts, func(a work.Attempt) bool { return a.ItemID == "build" && a.Outcome == work.OutcomeOpen })
	if index < 0 {
		t.Fatal("missing scheduled build attempt")
	}
	binding := workskillv1.Binding{
		Ref:           workskillv1.AttemptRef{WorkID: id, ExecutionRequestID: state.Attempts[index].ExecutionRequestID},
		HostAttemptID: "host-" + id, HostFence: "1", HostGeneration: 1,
	}
	ctx := t.Context()
	skills := workruntime.NewSkills(store).WithClock(fixedClock{})
	opened, err := skills.OpenProject(ctx, binding, workskillv1.CatalogVersionV1, workskillv1.SkillNamesV1())
	if err != nil || !opened.ProjectWorkspace {
		t.Fatalf("project skill session not opened: %+v, %v", opened, err)
	}
	w := workruntime.NewWorkspace(store, workruntime.FolderPolicy{UID: os.Getuid()}).WithGate(resources).
		WithProjectBoxes(store, resources, s.g)
	checked, err := w.Execute(ctx, workruntime.WorkspaceRequest{ContainerID: "container-" + id, Project: &binding, Mode: "write"})
	if err != nil || checked.RealPath == "" {
		t.Fatalf("registered child workspace not opened: %+v, %v", checked, err)
	}
	return checked.RealPath
}
