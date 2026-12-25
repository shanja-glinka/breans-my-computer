package gitbox_test

import (
	"encoding/json"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestProjectRecheckReadsTheOwnersRevisionWithoutReapplyingAChild(t *testing.T) {
	s, _, client := projectScenario(t)
	build := openProject(t, client, "build-a", true)
	child := projectPath(t, client, build, workbridgev1.WorkspaceWrite)
	base := git(t, child, "rev-parse", "HEAD")
	commitProjectFile(t, child, "old.txt", "previous implementation")
	first := openProject(t, client, "verify-a", true)
	box := projectPath(t, client, first, workbridgev1.WorkspaceRead)
	version := git(t, box, "rev-parse", "HEAD")
	if version == base {
		t.Fatal("the first writer was not integrated")
	}
	digest, err := s.g.TreeDigest(t.Context(), box)
	if err != nil {
		t.Fatal(err)
	}
	s.edit(t, scenWork, func(st *work.State) {
		p := st.Project
		p.ObservedRevision = version + ":" + digest
		p.Groups[0].CheckedRevision, p.Groups[0].VerifiedBy = p.ObservedRevision, "attempt-verify-a"
		p.Groups[1].Recheck, p.Groups[1].After = 1, []int{1}
		for i := range st.Items {
			it := &st.Items[i]
			switch it.ID {
			case "group-a", "build-a", "verify-a":
				it.State = work.ItemDone
			}
		}
		for i := range st.Attempts {
			a := &st.Attempts[i]
			if a.ItemID == "verify-a" {
				a.Outcome = work.OutcomeSubmitted
				a.Result = &work.Result{ItemID: a.ItemID, AttemptID: a.ID, SubmittedBy: a.ParticipantID, Text: "previous version", Evidence: []string{"verified", "#1 previous implementation"}}
			}
		}
	})
	// Both worktrees are private to this test. Simulate an owner moving the
	// Work branch back before the child while retaining its registered path.
	git(t, box, "reset", "--hard", base)
	recheck := openProject(t, client, "verify-b", true)
	if got := projectPath(t, client, recheck, workbridgev1.WorkspaceRead); got != box || git(t, got, "rev-parse", "HEAD") != base {
		t.Fatal("a read-only check restored a previously removed implementation")
	}
	commitProjectFile(t, box, "current.txt", "owner's new implementation")
	projectRefusal(t, client, recheck, workbridgev1.WorkspaceRead, "project_verification_tree_changed")
}

// The provider prepares its final report, then the checkout can still change
// while the terminal message is in flight. Exercise the real on-disk binding,
// independently of the domain tests which supply an explicit version check.
func TestProjectReportReadsGitAgainAfterPrepare(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		status, drift, paused bool
	}{
		{name: "unchanged"},
		{name: "edited", drift: true},
		{name: "status", status: true},
		{name: "status-after-edit", status: true, drift: true},
		{name: "paused-status-after-edit", status: true, drift: true, paused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drift := tc.drift
			s, workspace, client := projectScenario(t)
			build := openProject(t, client, "build-a", true)
			child := projectPath(t, client, build, workbridgev1.WorkspaceWrite)
			commitProjectFile(t, child, "cart.txt", "guest cart ready")
			verifier := openProject(t, client, "verify-a", true)
			box := projectPath(t, client, verifier, workbridgev1.WorkspaceRead)
			digest, err := s.g.TreeDigest(t.Context(), box)
			if err != nil {
				t.Fatal(err)
			}
			version := git(t, box, "rev-parse", "HEAD") + ":" + digest
			const observed = "#1 guest cart ready"
			s.edit(t, scenWork, func(st *work.State) {
				p := st.Project
				p.Groups, p.Needs = p.Groups[:1], p.Needs[:1]
				p.Pages[0].Numbers = []int{1}
				p.Groups[0].VerifiedBy, p.Groups[0].CheckedRevision = "attempt-verify-a", version
				p.ObservedRevision = version
				p.Reviews = []work.ProjectReview{{ItemID: "group-b", Cause: "final", Version: p.Version}}
				if tc.status {
					p.Finalized, p.Paused = true, tc.paused
					p.Reviews[0].Cause, p.Reviews[0].Number = "owner:status", 1
				}
				for i := range st.Items {
					it := &st.Items[i]
					switch it.ID {
					case "group-b":
						it.ReportOf, it.SourceMessageID = "group-a", p.Source
					case "group-a", "verify-a", "build-a":
						it.State = work.ItemDone
					}
				}
				for i := range st.Attempts {
					a := &st.Attempts[i]
					if a.ItemID == "verify-a" {
						a.Outcome = work.OutcomeSubmitted
						a.Result = &work.Result{ItemID: a.ItemID, AttemptID: a.ID, SubmittedBy: a.ParticipantID, Text: "read cart.txt", Evidence: []string{"verified", observed}}
					}
				}
			})
			report := openProject(t, client, "group-b", false)
			action, err := json.Marshal(workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "Guest cart verified", Evidence: []string{"report", observed}})
			if err != nil {
				t.Fatal(err)
			}
			args, err := json.Marshal(workskillv1.PrepareArgs{RequestID: "report", Action: action})
			if err != nil {
				t.Fatal(err)
			}
			skills := workruntime.NewSkills(s.store).WithClock(fixedClock{}).WithProjectWorkspace(workspace)
			result, err := skills.Call(t.Context(), report, workskillv1.Call{RequestID: "report", Operation: workskillv1.OperationPrepare, Args: args})
			if err != nil || result.Status != workskillv1.StatusPending {
				t.Fatalf("stage final report: %+v, %v", result, err)
			}
			if drift {
				commitProjectFile(t, box, "cart.txt", "guest cart broken")
			}
			recorder := workruntime.NewRecordResult(s.store).WithProjectWorkspace(workspace).WithClock(fixedClock{})
			if _, err := recorder.Execute(t.Context(), workruntime.ResultRequest{WorkID: scenWork, Report: workstate.ExecutionReport{ExecutionRequestID: report.Ref.ExecutionRequestID, Status: workstate.ExecutionSucceeded}}); err != nil {
				t.Fatal(err)
			}
			after := s.state(t)
			group := after.Project.Groups[0]
			if after.Project.Finalized == drift || (group.VerifiedBy == "") != drift || (group.CheckedRevision == version) == drift {
				t.Fatalf("wrong terminal decision, edited=%t, finalized=%t, group=%+v", drift, after.Project.Finalized, group)
			}
			if tc.status && drift {
				reviews := after.Project.Reviews
				if len(reviews) != 2 || !reviews[1].StatusChanged || reviews[1].Number != 1 || after.ExecutionStopped(reviews[1].ItemID) || after.Project.Paused != tc.paused {
					t.Fatalf("stale answer did not schedule an explanation in the same project: %+v", reviews)
				}
			}
			for _, a := range after.Attempts {
				if a.ItemID == "group-b" && a.Result != nil && (a.Result.ServiceAction == "project_stale") == drift {
					return
				}
			}
			t.Fatal("terminal result was lost or stale text was not made internal")
		})
	}
}
