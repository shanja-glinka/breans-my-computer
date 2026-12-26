package gitbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// runWords answers for the runs of the attempts as Core does; a run it has no word for is unknown.
type runWords map[string]workstate.ExecutionStatus

func (w runWords) Start(context.Context, work.Outgoing) (workstate.ExecutionReport, error) {
	return workstate.ExecutionReport{}, errors.New("nothing starts here")
}

func (w runWords) Cancel(ctx context.Context, id string) (workstate.ExecutionReport, error) {
	return w.Status(ctx, id)
}

func (w runWords) Status(_ context.Context, id string) (workstate.ExecutionReport, error) {
	status, ok := w[id]
	if !ok {
		status = workstate.ExecutionUnknownEffect
	}
	return workstate.ExecutionReport{ExecutionRequestID: id, Status: status}, nil
}

// cutRig is the program that records a turn that was cut off and prepares the next one.
type cutRig struct {
	s         *scen
	workspace *workruntime.Workspace
	client    *workapi.Client
	runs      runWords
	facts     *workruntime.AttemptFacts
	results   *workruntime.RecordResult
	next      *workruntime.Interrupted
	now       int64
}

func newCutRig(t *testing.T, s *scen, workspace *workruntime.Workspace, client *workapi.Client) *cutRig {
	t.Helper()
	r := &cutRig{s: s, workspace: workspace, client: client, runs: runWords{}, now: fixedClock{}.Now().UnixMilli()}
	r.facts = workruntime.NewAttemptFacts(s.store, s.store, r.runs, func() int64 { r.now += 60_000; return r.now })
	r.results = workruntime.NewRecordResult(s.store).WithClock(fixedClock{}).WithProjectWorkspace(workspace).WithAttemptFacts(r.facts)
	r.next = workruntime.NewInterrupted(workspace, r.facts, s.g)
	return r
}

func (r *cutRig) report(t *testing.T, id string, status workstate.ExecutionStatus, reason string) {
	t.Helper()
	rep := workstate.ExecutionReport{ExecutionRequestID: id, Status: status, Reason: reason}
	for range 2 { // the report comes twice: a repeat is the same report whatever is known by then
		if _, err := r.results.Execute(t.Context(), workruntime.ResultRequest{WorkID: scenWork, Report: rep}); err != nil {
			t.Fatal(err)
		}
	}
}

func attemptAt(t *testing.T, st work.State, id string) work.Attempt {
	t.Helper()
	i := slices.IndexFunc(st.Attempts, func(a work.Attempt) bool { return a.ExecutionRequestID == id })
	if i < 0 {
		t.Fatalf("no attempt %q", id)
	}
	return st.Attempts[i]
}

// again gives the item its next attempt, as a schedule does.
func again(t *testing.T, s *scen, itemID, id string) {
	t.Helper()
	s.edit(t, scenWork, func(st *work.State) {
		for i := range st.Items {
			it := &st.Items[i]
			if it.ID != itemID {
				continue
			}
			it.State, it.WaitReason, it.WaitDetail = work.ItemRunning, "", ""
			it.Generation++
			st.Attempts = append(st.Attempts, work.Attempt{
				ID: "attempt-" + id, ItemID: it.ID, ExecutionRequestID: id, Outcome: work.OutcomeOpen, Generation: it.Generation, ParticipantID: it.AssigneeID,
				Snapshot: work.Snapshot{ConfigRevision: st.Work.ConfigRevision, Schema: true, Role: it.Role},
			})
		}
	})
}

func handIn(t *testing.T, r *cutRig, binding workskillv1.Binding, id string) workskillv1.Response {
	t.Helper()
	sk := workruntime.NewSkills(r.s.store).WithClock(fixedClock{}).WithProjectWorkspace(r.workspace)
	action, err := json.Marshal(workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "Done", Evidence: []string{"checked", "looked at the files"}})
	if err != nil {
		t.Fatal(err)
	}
	args, err := json.Marshal(workskillv1.PrepareArgs{RequestID: id, Action: action})
	if err != nil {
		t.Fatal(err)
	}
	res, err := sk.Call(t.Context(), binding, workskillv1.Call{RequestID: id, Operation: workskillv1.OperationPrepare, Args: args})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestALimitInTheMiddleOfAWriteGoesOnWithTheFilesOfTheTask(t *testing.T) {
	s, workspace, client := projectScenario(t)
	r := newCutRig(t, s, workspace, client)
	// Another task of the same group works in the same copy after this one.
	s.edit(t, scenWork, func(st *work.State) {
		st.Work.Participants[0].Roles = []string{"plan", "build", "verify"}
		st.Work.Participants = append(st.Work.Participants, work.Participant{ID: "reader", AgentID: "a3", Roles: []string{"review"}, DefaultRole: "review"},
			work.Participant{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator})
		plan, other := projectItem("plan-a", "group-a", "plan"), projectItem("build-a2", "group-a", "build")
		plan.WorkID, plan.State, plan.AuthorID, plan.AcceptedSeq = scenWork, work.ItemDone, work.CooperatorID, 1
		other.WorkID, other.AuthorID, other.After, other.AcceptedSeq = scenWork, work.CooperatorID, []string{plan.ID}, 9
		for i := range st.Items {
			switch st.Items[i].ID {
			case "group-a":
				st.Items[i].AssigneeID = work.CooperatorID
			case "build-a":
				st.Items[i].AuthorID, st.Items[i].After, st.Items[i].AcceptedSeq = work.CooperatorID, []string{plan.ID}, 5
			}
		}
		st.Items = append(st.Items, plan, other)
		st.Attempts = append(st.Attempts, work.Attempt{
			ID: "attempt-plan-a", ItemID: plan.ID, ExecutionRequestID: plan.ID, Outcome: work.OutcomeSubmitted, Generation: 1, ParticipantID: "p1",
			Result: &work.Result{ItemID: plan.ID, AttemptID: "attempt-plan-a", SubmittedBy: "p1", Text: "Plan", Evidence: []string{
				"plan", `{"goal":"First","files":["a.txt","new.txt"],"check":"look"}`, `{"goal":"Second","files":["b.txt"],"check":"look"}`,
			}},
		}, work.Attempt{
			ID: "attempt-build-a2", ItemID: other.ID, ExecutionRequestID: other.ID, Outcome: work.OutcomeOpen, Generation: 1, ParticipantID: "p1",
			Snapshot: work.Snapshot{ConfigRevision: st.Work.ConfigRevision, Schema: true, Role: "build"},
		})
	})
	first := openProject(t, client, "build-a", true)
	copyDir := projectPath(t, client, first, workbridgev1.WorkspaceWrite)
	writeFile(t, filepath.Join(copyDir, "a.txt"), "half of the work", 0o600)
	writeFile(t, filepath.Join(copyDir, "new.txt"), "a new file", 0o600)
	git(t, copyDir, "add", "new.txt")
	reset := fixedClock{}.Now().Add(time.Hour).Format(time.RFC3339)
	r.report(t, "build-a", workstate.ExecutionFailed, workbridgev1.ReasonProviderLimit+":"+reset)
	st := s.state(t)
	item, _ := st.Item("build-a")
	if att := attemptAt(t, st, "build-a"); att.Outcome != work.OutcomeFailed || item.State != work.ItemReady || item.Attempts != 1 {
		t.Fatalf("a limit in a copy of the work must go on by itself: %+v, attempt %+v", item, att)
	}
	if notes, _, _ := r.next.Prepare(t.Context(), st, fixedClock{}.Now().UnixMilli()); st.Hold != nil && notes != nil {
		t.Fatalf("the notes are read while the work is held: %+v", notes)
	}
	s.edit(t, scenWork, func(st *work.State) { st.Hold = nil })
	notes, _, _ := r.next.Prepare(t.Context(), s.state(t), fixedClock{}.Now().UnixMilli())
	if len(notes) != 1 || notes[0].ExecutionRequestID != "build-a" || !strings.Contains(notes[0].Text, "a.txt") || !strings.Contains(notes[0].Text, "new: new.txt") {
		t.Fatalf("the next attempt does not learn what is in the copy: %+v", notes)
	}
	// The files belong to the task that wrote them: another one never starts from them.
	stranger := openProject(t, client, "build-a2", true)
	projectRefusal(t, client, stranger, workbridgev1.WorkspaceWrite, "project_box_dirty")
	again(t, s, "build-a", "build-a-again")
	second := openProject(t, client, "build-a-again", true)
	if got := projectPath(t, client, second, workbridgev1.WorkspaceWrite); got != copyDir {
		t.Fatalf("the task goes on in %s, not in its copy %s", got, copyDir)
	}
	if raw, err := os.ReadFile(filepath.Join(copyDir, "a.txt")); err != nil || string(raw) != "half of the work" {
		t.Fatalf("the files of the previous attempt changed: %q, %v", raw, err)
	}
	writeFile(t, filepath.Join(copyDir, "a.txt"), "the whole work", 0o600)
	if res := handIn(t, r, second, "whole"); res.Status != workskillv1.StatusPending {
		t.Fatalf("the second attempt cannot hand in: %+v", res)
	}
	r.report(t, "build-a-again", workstate.ExecutionSucceeded, "")
	if att := attemptAt(t, s.state(t), "build-a-again"); att.Outcome != work.OutcomeSubmitted {
		t.Fatalf("the work of both attempts is not handed in: %+v", att)
	}
	if git(t, copyDir, "show", "HEAD:a.txt") != "the whole work" || git(t, copyDir, "show", "HEAD:new.txt") != "a new file" || git(t, copyDir, "status", "--porcelain") != "" {
		t.Fatal("the result does not hold the files of both attempts")
	}
}

func TestAPushThatWasCutOffAsksTheOwnerAndWaitsForTheOldRun(t *testing.T) {
	s, workspace, client := projectScenario(t)
	r := newCutRig(t, s, workspace, client)
	push := workrole.Tool{Name: "publish", Purpose: "Send the branch", WhenToUse: "At the end", Command: "git push origin HEAD", ChangesState: true}
	if err := s.store.ReplaceRoleTools(t.Context(), scenWork, map[string][]workrole.Tool{"build": {push}}); err != nil {
		t.Fatal(err)
	}
	openProject(t, client, "build-a", true)
	// The program died between the start of the command and its end.
	if _, err := s.store.BeginToolCall(t.Context(), workstate.ToolCall{
		WorkID: scenWork, ExecutionRequestID: "build-a", RoleKey: "build", ToolName: "publish", Digest: push.Fingerprint(), Outcome: workstate.ToolStarted, External: true,
	}); err != nil {
		t.Fatal(err)
	}
	r.report(t, "build-a", workstate.ExecutionFailed, "process_gone")
	st := s.state(t)
	item, _ := st.Item("build-a")
	if item.State != work.ItemWaiting || item.WaitReason != work.WaitExecutor || item.FailureReason != "external_unconfirmed:github_push" || item.Attempts != 0 {
		t.Fatalf("a push without a known end must ask the owner: %+v", item)
	}
	command := workruntime.NewCommand(s.store).WithClock(fixedClock{}).WithAttemptFacts(r.facts)
	if _, err := command.Execute(t.Context(), workruntime.CommandRequest{
		WorkID: scenWork, CommandID: "answer", Actor: "owner", Origin: threadcore.OriginHuman,
		Op: work.ReconcileInput{ItemID: "build-a", ExecutionRequestID: "build-a", Finding: work.FindingHappened},
	}); err != nil {
		t.Fatal(err)
	}
	st = s.state(t)
	if item, _ = st.Item("build-a"); item.State != work.ItemWaiting || item.WaitReason != work.WaitRunEnd || attemptAt(t, st, "build-a").ReconciledOutcome != work.OutcomeFailed {
		t.Fatalf("the word of the owner must not let a second writer in: %+v", item)
	}
	if _, ended, _ := r.next.Prepare(t.Context(), st, 0); len(ended) != 0 {
		t.Fatalf("an unknown run is taken for ended: %v", ended)
	}
	r.runs["build-a"] = workstate.ExecutionFailed
	_, ended, _ := r.next.Prepare(t.Context(), st, 0)
	if !slices.Equal(ended, []string{"build-a"}) {
		t.Fatalf("the proof of the end did not come through: %v", ended)
	}
	if _, st, err := s.store.Apply(t.Context(), scenWork, "schedule", "fp", func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return st.Schedule(work.ScheduleInput{CommandRef: "schedule", Origin: threadcore.OriginSystem, NowMs: 1, EndedRuns: ended})
	}); err != nil {
		t.Fatal(err)
	} else if item, _ := st.Item("build-a"); item.State != work.ItemReady || item.Attempts != 1 {
		t.Fatalf("the task does not go on after the proof: %+v", item)
	}
}

func TestTwoFinishedPartsAreCombinedByATaskOfTheTeam(t *testing.T) {
	s, workspace, client := projectScenario(t)
	r := newCutRig(t, s, workspace, client)
	s.edit(t, scenWork, func(st *work.State) {
		author := st.Work.Participants[0]
		author.ID = "p2"
		author.Roles = []string{"build"}
		st.Work.Participants[0].Roles = []string{"plan", "build", "review", "verify"}
		st.Work.Participants = append(st.Work.Participants, author)
		for i := range st.Items {
			switch st.Items[i].ID {
			case "build-a":
				st.Items[i].AssigneeID, st.Items[i].AuthorID = "p2", work.CooperatorID
			case "verify-a":
				st.Items[i].After, st.Items[i].AuthorID = []string{"build-a"}, work.CooperatorID
			}
		}
		for i := range st.Attempts {
			if st.Attempts[i].ItemID == "build-a" {
				st.Attempts[i].ParticipantID = "p2"
			}
		}
	})
	copyDir := projectPath(t, client, openProject(t, client, "build-a", true), workbridgev1.WorkspaceWrite)
	part := commitProjectFile(t, copyDir, "a.txt", "the part\n")
	other := commitProjectFile(t, s.box, "a.txt", "the other part\n")
	s.edit(t, scenWork, func(st *work.State) {
		st.Work.Roles[1].ReviewBy = ""
		for i := range st.Items {
			if st.Items[i].ID == "build-a" {
				st.Items[i].State = work.ItemDone
			}
		}
		for i := range st.Attempts {
			if a := &st.Attempts[i]; a.ItemID == "build-a" {
				a.Outcome, a.Result = work.OutcomeSubmitted, &work.Result{ItemID: a.ItemID, AttemptID: a.ID, SubmittedBy: "p2", Text: "done"}
			}
		}
	})
	verify := openProject(t, client, "verify-a", true)
	projectRefusal(t, client, verify, workbridgev1.WorkspaceRead, "project_box_conflict")
	projectRefusal(t, client, verify, workbridgev1.WorkspaceRead, "project_attempt_unavailable")
	st := s.state(t)
	i := slices.IndexFunc(st.Items, func(it work.Item) bool { return it.MergeOf == "build-a" })
	if i < 0 || st.Items[i].AssigneeID != "p2" || st.Items[i].Merge == nil || st.Items[i].Merge.PartHead != part || st.Items[i].Merge.OtherHead != other ||
		!slices.Equal(st.Items[i].Merge.Files, []string{"a.txt"}) {
		t.Fatalf("no task combines the two parts: %+v", st.Items)
	}
	mergeID := st.Items[i].ID
	if v, _ := st.Item("verify-a"); v.State != work.ItemWaiting || v.Attempts != 0 || attemptAt(t, st, "verify-a").Outcome != work.OutcomeSuspended {
		t.Fatalf("the verification must wait and lose nothing: %+v", v)
	}
	again(t, s, mergeID, "merge-1")
	binding := openProject(t, client, "merge-1", true)
	if got := projectPath(t, client, binding, workbridgev1.WorkspaceWrite); got != copyDir {
		t.Fatalf("the parts are combined in %s, not in %s", got, copyDir)
	}
	raw, err := os.ReadFile(filepath.Join(copyDir, "a.txt"))
	if err != nil || !strings.Contains(string(raw), "the part") || !strings.Contains(string(raw), "the other part") || !strings.Contains(string(raw), "<<<<<<<") {
		t.Fatalf("both versions must be in the file: %q, %v", raw, err)
	}
	if res := handIn(t, r, binding, "too-early"); res.Status != workskillv1.StatusRefused || !strings.Contains(res.Message, "project_merge_markers_left") {
		t.Fatalf("an unfinished merge is handed in: %+v", res)
	}
	writeFile(t, filepath.Join(copyDir, "a.txt"), "the part and the other part\n", 0o600)
	if res := handIn(t, r, binding, "in-time"); res.Status != workskillv1.StatusPending {
		t.Fatalf("a finished merge is refused: %+v", res)
	}
	r.report(t, "merge-1", workstate.ExecutionSucceeded, "")
	st = s.state(t)
	if att := attemptAt(t, st, "merge-1"); att.Outcome != work.OutcomeSubmitted {
		t.Fatalf("the merge is not handed in: %+v", att)
	}
	again(t, s, "verify-a", "verify-again")
	box := projectPath(t, client, openProject(t, client, "verify-again", true), workbridgev1.WorkspaceRead)
	if raw, err := os.ReadFile(filepath.Join(box, "a.txt")); err != nil || string(raw) != "the part and the other part\n" {
		t.Fatalf("the verification does not see both changes: %q, %v", raw, err)
	}
}

func TestTheVersionOfTheOwnerIsBroughtToTheTeamAndTheirFolderStays(t *testing.T) {
	s := newScen(t, work.Item{ID: "x1", State: work.ItemReady, Goal: "Combine the changes", Role: "dev", Generation: 0})
	box := workruntime.PlanBox(s.repo, scenWork)
	git(t, s.repo, "worktree", "add", "-q", "-b", box.Branch, box.Path)
	if err := s.store.SetFolder(t.Context(), scenWork, box.Path, "write"); err != nil {
		t.Fatal(err)
	}
	if err := s.uc.EnsureRecorded(t.Context(), scenWork); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"user.name", "user.email"} {
		git(t, s.repo, "config", name, "fixture@example.com")
	}
	commitProjectFile(t, box.Path, "a.txt", "the team\n")
	commitProjectFile(t, s.repo, "a.txt", "the owner\n")
	s.edit(t, scenWork, func(st *work.State) {
		st.Work.Participants[0].RoleGrants = []work.RoleGrant{{Key: "dev", Workspace: workbridgev1.WorkspaceWrite}}
		st.Resource.Result = work.BoxResult{State: work.ResultBlocked, Reason: work.ResultTeamWorking, Version: "v1"}
	})
	before := git(t, s.repo, "rev-parse", "HEAD") + git(t, s.repo, "status", "--porcelain")
	r := newCutRig(t, s, projectWorkspace(s), nil)
	_, _, combine := r.next.Prepare(t.Context(), s.state(t), 0)
	if !strings.Contains(combine, "a.txt") {
		t.Fatalf("the team is not told about the version of the owner: %q", combine)
	}
	head := git(t, box.Path, "rev-parse", "HEAD")
	s.edit(t, scenWork, func(*work.State) {})
	if _, _, repeated := r.next.Prepare(t.Context(), s.state(t), 0); repeated != combine || git(t, box.Path, "rev-parse", "HEAD") != head {
		t.Fatalf("a repeat merged once more or told something else: %q", repeated)
	}
	if after := git(t, s.repo, "rev-parse", "HEAD") + git(t, s.repo, "status", "--porcelain"); after != before {
		t.Fatalf("the folder of the owner changed: %q, was %q", after, before)
	}
}

// heldCopy is the journal of the runs of the projects with one run in the copy.
type heldCopy struct {
	jobs    []projectjobs.Job
	stopped []string
}

func (h *heldCopy) Prepare(context.Context, string, string) (projectjobs.Readiness, error) {
	return projectjobs.Readiness{}, nil
}

func (h *heldCopy) Release(context.Context, string) error { return nil }

func (h *heldCopy) RunsIn(string) ([]projectjobs.Job, error) { return slices.Clone(h.jobs), nil }

func (h *heldCopy) StopOf(_ context.Context, _ string, is func(projectjobs.Request) bool) error {
	h.jobs = slices.DeleteFunc(h.jobs, func(j projectjobs.Job) bool {
		if is(j.Request) {
			h.stopped = append(h.stopped, j.Request.ExecutionID)
			return true
		}
		return false
	})
	return nil
}

func TestAWriterWaitsUntilTheCopyIsFree(t *testing.T) {
	s, workspace, client := projectScenario(t)
	r := newCutRig(t, s, workspace, client)
	held := &heldCopy{}
	s.uc.WithPreparation(held)
	copyDir := projectPath(t, client, openProject(t, client, "build-a", true), workbridgev1.WorkspaceWrite)
	s.edit(t, scenWork, func(st *work.State) {
		for i := range st.Attempts {
			if st.Attempts[i].ItemID == "build-a" {
				st.Attempts[i].Outcome = work.OutcomeUnknownEffect
			}
		}
	})
	again(t, s, "build-a", "build-a-again")
	waits := func(want bool, why string) {
		t.Helper()
		if got, err := r.next.AdmitWriter(t.Context(), scenWork, "build-a-again"); err != nil || got != want {
			t.Fatalf("%s: waiting %v, %v", why, got, err)
		}
	}
	waits(true, "the previous run may be alive")
	r.runs["build-a"] = workstate.ExecutionCancelled
	lock := filepath.Join(git(t, copyDir, "rev-parse", "--absolute-git-dir"), "index.lock")
	writeFile(t, lock, "", 0o600)
	held.jobs = []projectjobs.Job{
		{Request: projectjobs.Request{Kind: projectjobs.KindRun, ExecutionID: "build-a"}},
		{Request: projectjobs.Request{Kind: projectjobs.KindRun, ExecutionID: "build-b"}},
	}
	waits(true, "a run of a live attempt is in the copy")
	if !slices.Equal(held.stopped, []string{"build-a"}) {
		t.Fatalf("only the run of the attempt that is over is stopped: %v", held.stopped)
	}
	held.jobs = nil
	waits(true, "git was killed a moment ago")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	waits(false, "the copy is free")
	if _, err := os.Lstat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the lock of a dead git stays: %v", err)
	}
}

// deafJournal is the store of the tools whose record of a call cannot be written.
type deafJournal struct{ workstate.RoleToolStore }

func (deafJournal) BeginToolCall(context.Context, workstate.ToolCall) (int64, error) {
	return 0, errors.New("the disk is full")
}

// watchedTool runs a program that reports how many run at once.
type watchedTool struct {
	store        workstate.RoleToolStore
	running, max atomic.Int32
	ran          atomic.Int32
	kept         atomic.Bool
}

func (w *watchedTool) Run(ctx context.Context, _ string, _ workrole.Tool, _ map[string]string, _ time.Duration) (workruntime.ToolRun, error) {
	w.ran.Add(1)
	w.max.Store(max(w.max.Load(), w.running.Add(1)))
	defer w.running.Add(-1)
	calls, err := w.store.ToolCalls(ctx, scenWork)
	w.kept.Store(err == nil && slices.ContainsFunc(calls, func(c workstate.ToolCall) bool { return c.Outcome == workstate.ToolStarted && c.External }))
	time.Sleep(50 * time.Millisecond)
	return workruntime.ToolRun{}, nil
}

func TestAnExternalCommandIsKeptBeforeItRunsAndRunsAlone(t *testing.T) {
	s, workspace, client := projectScenario(t)
	push := workrole.Tool{Name: "publish", Purpose: "Send the branch", WhenToUse: "At the end", Command: "git push origin HEAD", ChangesState: true}
	if err := s.store.ReplaceRoleTools(t.Context(), scenWork, map[string][]workrole.Tool{"build": {push}}); err != nil {
		t.Fatal(err)
	}
	binding := openProject(t, client, "build-a", true)
	projectPath(t, client, binding, workbridgev1.WorkspaceWrite)
	program := &watchedTool{store: s.store}
	deaf := workruntime.NewRoleToolCalls(s.store, deafJournal{s.store}, s.store, program, fixedClock{}, t.TempDir()).WithProjectWorkspace(workspace)
	if res, err := deaf.Call(t.Context(), binding, workskillv1.ToolCall{Name: "publish"}); err != nil || res.Code != workskillv1.CodeToolUnavailable || program.ran.Load() != 0 {
		t.Fatalf("a command nobody will remember has run: %+v, %v", res, err)
	}
	tools := workruntime.NewRoleToolCalls(s.store, s.store, s.store, program, fixedClock{}, t.TempDir()).WithProjectWorkspace(workspace)
	var calls sync.WaitGroup
	for range 3 {
		calls.Go(func() {
			if res, err := tools.Call(t.Context(), binding, workskillv1.ToolCall{Name: "publish"}); err != nil || res.Status != workskillv1.StatusApplied {
				t.Errorf("the command did not run: %+v, %v", res, err)
			}
		})
	}
	calls.Wait()
	if program.ran.Load() != 3 || program.max.Load() != 1 || !program.kept.Load() {
		t.Fatalf("ran %d, at once %d, kept before the start %v", program.ran.Load(), program.max.Load(), program.kept.Load())
	}
	kept, err := s.store.ToolCalls(t.Context(), scenWork)
	if err != nil || len(kept) != 3 || slices.ContainsFunc(kept, func(c workstate.ToolCall) bool { return c.Outcome != workstate.ToolSucceeded }) {
		t.Fatalf("the ends of the calls: %+v, %v", kept, err)
	}
}
