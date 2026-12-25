package gitbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestProjectSnapshotCommitsOnlyApprovedFilesAndReplays(t *testing.T) {
	g, repo, parent := resourceRig(t)
	git(t, repo, "config", "user.name", "Fixture Owner")
	git(t, repo, "config", "user.email", "owner@example.com")
	key := strings.Repeat("a", 64)
	child, err := g.ProjectBox(t.Context(), parent, key, true)
	if err != nil {
		t.Fatal(err)
	}
	base, err := g.CleanProjectChildHead(t.Context(), parent, key)
	if err != nil {
		t.Fatal(err)
	}
	input := workstate.ProjectSnapshot{Parent: parent, Box: key, Base: base, Attempt: strings.Repeat("b", 64), Paths: []string{"a.txt", "feature.txt"}}
	writeFile(t, filepath.Join(child, "a.txt"), "updated tracked file", 0o600)
	writeFile(t, filepath.Join(child, "feature.txt"), "new expected file", 0o600)
	unknown := filepath.Join(child, "scratch.txt")
	writeFile(t, unknown, "outside the planned paths", 0o600)
	admit := func(context.Context) error { return nil }
	if err := g.SnapshotProjectBox(t.Context(), input, admit); !errors.Is(err, workstate.ErrProjectSnapshotScope) {
		t.Fatalf("unexpected snapshot scope result: %v", err)
	}
	if git(t, child, "rev-parse", "HEAD") != base || git(t, child, "diff", "--cached", "--name-only") != "" {
		t.Fatal("an out-of-scope change moved the ref or staged files")
	}
	if err := os.Remove(unknown); err != nil {
		t.Fatal(err)
	}
	denied := errors.New("the attempt stopped before ref update")
	if err := g.SnapshotProjectBox(t.Context(), input, func(context.Context) error { return denied }); !errors.Is(err, denied) {
		t.Fatalf("stale attempt was not refused: %v", err)
	}
	if git(t, child, "rev-parse", "HEAD") != base || git(t, child, "diff", "--cached", "--name-only") != "" {
		t.Fatal("a stopped attempt moved the ref or staged files")
	}
	if err := g.SnapshotProjectBox(t.Context(), input, admit); err != nil {
		t.Fatal(err)
	}
	head := git(t, child, "rev-parse", "HEAD")
	if head == base || git(t, child, "status", "--porcelain") != "" || git(t, child, "show", "HEAD:feature.txt") != "new expected file" {
		t.Fatal("the child did not retain a clean snapshot of the requested files")
	}
	if got := git(t, child, "show", "-s", "--format=%an <%ae> %cn <%ce>", "HEAD"); got != "Fixture Owner <owner@example.com> Fixture Owner <owner@example.com>" {
		t.Fatalf("snapshot did not use configured human identity: %q", got)
	}
	if err := g.SnapshotProjectBox(t.Context(), input, admit); err != nil || git(t, child, "rev-parse", "HEAD") != head {
		t.Fatalf("a repeated snapshot advanced the child ref: %v", err)
	}
	// Simulate a process stopping after the ref advanced but before it could align its child index.
	git(t, child, "read-tree", base)
	if err := g.SnapshotProjectBox(t.Context(), input, admit); err != nil || git(t, child, "rev-parse", "HEAD") != head || git(t, child, "status", "--porcelain") != "" {
		t.Fatalf("snapshot recovery did not restore the expected child index: %v", err)
	}
	if git(t, parent, "rev-parse", "HEAD") != base || git(t, repo, "rev-parse", "HEAD") != base || git(t, repo, "status", "--porcelain") != "" {
		t.Fatal("the snapshot touched another checkout")
	}
}

func TestProjectSnapshotRecordsOnlyAfterTrustedTerminal(t *testing.T) {
	s, workspace, client := projectScenario(t)
	s.edit(t, scenWork, func(st *work.State) {
		plan := projectItem("plan-a", "group-a", "plan")
		plan.WorkID, plan.State, plan.AuthorID = scenWork, work.ItemDone, work.CooperatorID
		st.Items = append(st.Items, plan)
		planResult := work.Result{
			ItemID: "plan-a", AttemptID: "attempt-plan-a", SubmittedBy: "p1", Text: "Plan",
			Evidence: []string{"plan", `{"goal":"Add a result","check":"check planned.txt","files":["planned.txt"]}`},
		}
		st.Attempts = append(st.Attempts, work.Attempt{
			ID: planResult.AttemptID, ItemID: plan.ID, Generation: plan.Generation,
			ExecutionRequestID: "plan-a", ParticipantID: plan.AssigneeID, Outcome: work.OutcomeSubmitted, Result: &planResult,
		})
		for i := range st.Items {
			if st.Items[i].ID == "group-a" {
				st.Items[i].AssigneeID = work.CooperatorID
			}
			if st.Items[i].ID == "build-a" {
				st.Items[i].AuthorID = work.CooperatorID
				st.Items[i].After, st.Items[i].AcceptedSeq = []string{"plan-a"}, 10
			}
		}
	})
	if got := s.state(t).ProjectBuildFiles("build-a"); len(got) != 1 || got[0] != "planned.txt" {
		t.Fatalf("test has no approved plan scope: %v", got)
	}
	build := openProject(t, client, "build-a", true)
	child := projectPath(t, client, build, workbridgev1.WorkspaceWrite)
	base := git(t, child, "rev-parse", "HEAD")
	writeFile(t, filepath.Join(child, "planned.txt"), "planned outcome", 0o600)
	incomplete, err := client.ParticipantCall(t.Context(), build, workskillv1.Call{
		RequestID: "missing-check", Operation: workskillv1.OperationPrepare,
		Args: json.RawMessage(`{"request_id":"missing-check","action":{"action":"submit","text":"I changed the file","evidence":["wrote planned.txt"]}}`),
	})
	if err != nil || incomplete.Status != workskillv1.StatusRefused || git(t, child, "rev-parse", "HEAD") != base {
		t.Fatalf("unverified build prepared or committed: %+v, %v", incomplete, err)
	}
	got, err := client.ParticipantCall(t.Context(), build, workskillv1.Call{
		RequestID: "submit-build", Operation: workskillv1.OperationPrepare,
		Args: json.RawMessage(`{"request_id":"submit-build","action":{"action":"submit","text":"Implemented the approved result","evidence":["checked","planned.txt inspected"]}}`),
	})
	if err != nil || got.Status != workskillv1.StatusPending {
		t.Fatalf("prepared action: %+v, %v", got, err)
	}
	if git(t, child, "rev-parse", "HEAD") != base {
		t.Fatal("preparing the action committed before the provider stopped")
	}
	if err = client.CloseParticipant(t.Context(), build); err != nil {
		t.Fatal(err)
	}
	report := workruntime.ResultRequest{WorkID: scenWork, Report: workstate.ExecutionReport{ExecutionRequestID: build.Ref.ExecutionRequestID, Status: workstate.ExecutionSucceeded, Result: "done"}}
	recorder := workruntime.NewRecordResult(s.store).WithClock(fixedClock{}).WithProjectWorkspace(workspace)
	result, err := recorder.Execute(t.Context(), report)
	if err != nil || !result.Recorded || git(t, child, "rev-parse", "HEAD") == base || git(t, child, "status", "--porcelain") != "" {
		t.Fatalf("terminal report did not record the child snapshot: %v, recorded=%v", err, result.Recorded)
	}
	if git(t, child, "show", "HEAD:planned.txt") != "planned outcome" || git(t, s.box, "rev-parse", "HEAD") != base {
		t.Fatal("the terminal report did not freeze the expected task changes in the child alone")
	}
	for _, a := range s.state(t).Attempts {
		if a.ExecutionRequestID == build.Ref.ExecutionRequestID && a.Outcome == work.OutcomeSubmitted && a.Result != nil {
			return
		}
	}
	t.Fatal("the result was never submitted for independent review")
}

func TestProjectScopedBuildCannotOpenWithoutAcceptedPlan(t *testing.T) {
	_, _, client := projectScenarioWithScope(t, true)
	binding := openProject(t, client, "build-a", true)
	projectRefusal(t, client, binding, workbridgev1.WorkspaceWrite, "project_plan_scope_unavailable")
}
