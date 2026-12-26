package workruntime

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func developmentResponse() workbridgev1.AssemblyResponse {
	resp := developmentAssembly()
	resp.Service = serviceAnswerFixture()
	resp.Roles[1].DevelopmentStep = work.DevelopmentBuild
	resp.Roles[1].TakeoverBy = "senior"
	resp.Roles = append(resp.Roles,
		workbridgev1.AssemblyRole{Key: "analyst", Workspace: workbridgev1.WorkspaceRead, DevelopmentStep: work.DevelopmentPlan},
		workbridgev1.AssemblyRole{Key: "acceptor", Workspace: workbridgev1.WorkspaceRead, DevelopmentStep: work.DevelopmentVerify},
		workbridgev1.AssemblyRole{Key: "senior", Workspace: workbridgev1.WorkspaceWrite, ReviewBy: "reviewer"})
	for _, member := range [][2]string{{"analysis", "analyst"}, {"qa", "acceptor"}, {"senior", "senior"}, {"dev2", "executor"}} {
		id, key := member[0], member[1]
		resp.Participants = append(resp.Participants, workbridgev1.AssemblyParticipant{ParticipantID: id, AgentID: "agent-" + id, Roles: []string{key}, DefaultRole: key})
	}
	return resp
}

func developmentRig(t *testing.T) *rig {
	t.Helper()
	uc, r, _, _, _ := assemblyRig(t, developmentResponse())
	registerService(t, uc, r, "register", "asm-1")
	st := r.st.states[testWorkID]
	st.Work.Coop = true
	r.st.states[testWorkID] = st
	clock := &stepClock{now: time.UnixMilli(1000)}
	r.sched.WithClock(clock)
	r.results.WithClock(clock)
	r.send(t, "m", "root", "lead", "Build something")
	return r
}

func (r *rig) developmentTurn(t *testing.T, who string, a workbridgev1.Action) work.Item {
	t.Helper()
	r.run(t)
	st := r.st.states[testWorkID]
	active := itemsWhere(st, func(it work.Item) bool {
		return it.State == work.ItemRunning && (it.Role == who || it.AssigneeID == who)
	})
	if len(active) != 1 {
		for _, it := range st.Items {
			t.Logf("%s %s %s %s %s %s", it.ID, it.AssigneeID, it.Role, it.Kind, it.State, it.WaitReason)
		}
		t.Fatalf("want one active turn for %s, got %d", who, len(active))
	}
	item := active[0]
	exec := r.execOf(t, item.ID)
	if snap, ok := st.AttemptSnapshot(exec); !ok || (!snap.Development && item.AssigneeID != "lead") || !strings.Contains(snap.Context, "Development stage") {
		t.Fatalf("missing frozen instructions for %s", who)
	}
	if item.ParentID != "" && item.AssigneeID == work.CooperatorID {
		snap, _ := st.AttemptSnapshot(exec)
		if !strings.Contains(snap.Context, "Original request") || !strings.Contains(snap.Context, "Build something") {
			t.Fatal("cooperator did not receive the original request")
		}
		if a.Action == "delegate" && len(a.Parts) > 1 && (!strings.Contains(snap.Context, "Use a separate delegate") || !strings.Contains(snap.Context, a.Parts[0].AfterItems[0])) {
			t.Fatalf("missing actionable handover in %s", snap.Context)
		}
	}
	act := action(t, a)
	out, err := r.report(t, exec, act)
	if err != nil || !out.Receipt.Applied || !out.Recorded || r.item(t, item.ID).State == work.ItemFailed {
		t.Fatalf("%s %s outcome %+v, error %v, item %+v", who, a.Action, out, err, r.item(t, item.ID))
	}
	if a.Action == "accept_part" {
		if r.item(t, a.ItemID).State != work.ItemDone {
			t.Fatalf("%s not accepted %+v", a.ItemID, r.item(t, a.ItemID))
		}
	}
	if a.Action == "accept_part" || a.Action == "delegate" {
		before := len(r.st.states[testWorkID].Items)
		again, err := r.report(t, exec, act)
		if err != nil || !again.Receipt.Replayed || len(r.st.states[testWorkID].Items) != before {
			t.Fatalf("%s replay %+v %v", a.Action, again, err)
		}
	}
	return item
}

func (r *rig) acceptDevelopmentPlan(t *testing.T) work.Item {
	t.Helper()
	r.developmentTurn(t, "lead", workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{{Goal: "Deliver", AssigneeID: work.CooperatorID}}})
	board := r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{{Goal: "Plan", Role: "analyst"}}})
	plan := r.developmentTurn(t, "analyst", workbridgev1.Action{Action: "submit", Text: "Plan ready", Evidence: []string{"plan", `{"goal":"Add x","check":"go test ./x","files":["src/x"]}`}})
	r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "accept_part", ItemID: plan.ID})
	return r.item(t, board.ID)
}

func (r *rig) delegateDevelopment(t *testing.T, board work.Item, goal, source string) {
	t.Helper()
	after := []string{board.DependsOn[0]}
	if source != "" {
		after = append(after, source)
	}
	got := r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{
		{Goal: goal, Role: "executor", AfterItems: after},
		{Goal: "Check the entire original scenario", Role: "acceptor", After: []int{0}, AfterItems: after},
	}})
	if got.ID != board.ID {
		t.Fatalf("delegate outside the board %s", got.ID)
	}
}

const developmentAssignment = "Implement x incrementally in src/x and check with go test ./x"

func (r *rig) developmentPlan(t *testing.T) work.Item {
	t.Helper()
	board := r.acceptDevelopmentPlan(t)
	r.delegateDevelopment(t, board, developmentAssignment, "")
	return board
}

func TestDevelopmentAcceptanceAloneDoesNotDelegate(t *testing.T) {
	r := developmentRig(t)
	board := r.acceptDevelopmentPlan(t)
	if board.State != work.ItemReady || len(board.DependsOn) != 1 {
		t.Fatalf("acceptance posted tasks %+v", board)
	}
	for _, it := range r.st.states[testWorkID].Items {
		if it.Role == "executor" || it.Role == "acceptor" {
			t.Fatalf("unauthorized assignment %+v", it)
		}
	}
	r.schedule(t)
	if _, err := r.restart().Execute(t.Context(), []string{testWorkID}); err != nil {
		t.Fatal(err)
	}
	r.delegateDevelopment(t, board, developmentAssignment, "")
	if got := r.item(t, board.ID); got.State != work.ItemWaiting || len(got.DependsOn) != 3 {
		t.Fatalf("replayed delegate %+v", got)
	}
}

func (r *rig) developmentBuild(t *testing.T, reject bool) work.Item {
	t.Helper()
	submit := workbridgev1.Action{Action: "submit", Text: "Added x", Evidence: []string{"go test ./x passed"}}
	build := r.developmentTurn(t, "executor", submit)
	if reject {
		r.developmentTurn(t, "reviewer", workbridgev1.Action{Action: "review_verdict", Verdict: "changes_requested", Remarks: "Fix x"})
		fix := r.developmentTurn(t, "executor", submit)
		if fix.FixOf != build.ID {
			t.Fatalf("fix of %s, expected %s", fix.FixOf, build.ID)
		}
	}
	r.developmentTurn(t, "reviewer", workbridgev1.Action{Action: "review_verdict", Verdict: "approved", Remarks: "Diff and tests verified"})
	r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "accept_part", ItemID: build.ID})
	return build
}

func TestDevelopmentRunsReviewCorrectionsAndAcceptanceAfterRecovery(t *testing.T) {
	r := developmentRig(t)
	board := r.developmentPlan(t)
	r.schedule(t)
	if _, err := r.restart().Execute(t.Context(), []string{testWorkID}); err != nil {
		t.Fatal(err)
	}
	build := r.developmentBuild(t, true)
	if build.Goal != developmentAssignment {
		t.Fatalf("missing check %q", build.Goal)
	}
	gap := r.developmentTurn(t, "acceptor", workbridgev1.Action{Action: "submit", Text: "Missing scenario", Evidence: []string{"changes", `{"goal":"Fix y","check":"go test ./y","files":["src/y"]}`}})
	r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "accept_part", ItemID: gap.ID})
	if got := r.item(t, board.ID); got.State != work.ItemReady || len(got.DependsOn) != 3 {
		t.Fatalf("accepting findings posted a correction %+v", got)
	}
	r.delegateDevelopment(t, board, "Fix y in src/y and check with go test ./y", gap.ID)
	fix := r.developmentBuild(t, false)
	if !strings.Contains(fix.Goal, "Fix y") || r.item(t, build.ID).State != work.ItemDone {
		t.Fatal("the previous implementation was repeated")
	}
	verify := r.developmentTurn(t, "acceptor", workbridgev1.Action{Action: "submit", Text: "Passed", Evidence: []string{"verified", "go test ./... and manual scenario passed"}})
	r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "accept_part", ItemID: verify.ID})
	if r.item(t, board.ID).State != work.ItemReady {
		t.Fatalf("board not ready %+v", r.item(t, board.ID))
	}
	r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "submit", Text: "Verified"})
	r.developmentTurn(t, "lead", workbridgev1.Action{Action: "accept_part", ItemID: board.ID})
	r.developmentTurn(t, "lead", workbridgev1.Action{Action: "submit", Text: "Verified and ready"})
	if st := r.st.states[testWorkID]; r.item(t, "root").State != work.ItemSubmitted || len(st.Questions) != 0 {
		t.Fatal("owner should see a submitted result without routine questions")
	}
}

func TestDevelopmentBoundsAcceptanceReturns(t *testing.T) {
	r := developmentRig(t)
	board := r.developmentPlan(t)
	for i := range 3 {
		r.developmentBuild(t, false)
		gap := r.developmentTurn(t, "acceptor", workbridgev1.Action{Action: "submit", Text: fmt.Sprintf("Missing %d", i), Evidence: []string{"changes", `{"goal":"Fix","check":"go test","files":["x.go"]}`}})
		r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "accept_part", ItemID: gap.ID})
		if i < 2 {
			r.delegateDevelopment(t, board, "Fix x.go and run go test", gap.ID)
		}
	}
	if got := r.item(t, board.ID); got.State != work.ItemReady || len(got.DependsOn) != 7 {
		t.Fatalf("unbounded corrections %+v", got)
	}
	r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "submit", Text: "Two returns exhausted, missing scenario"})
	snap, _ := r.st.states[testWorkID].AttemptSnapshot(r.execOf(t, board.ID))
	if !strings.Contains(snap.Context, "still has findings") {
		t.Fatal("missing instruction to escalate unresolved findings")
	}
}

func TestDevelopmentDoesNotUpgradeARegisteredWork(t *testing.T) {
	before := developmentResponse()
	for i := range before.Roles {
		before.Roles[i].DevelopmentStep = ""
	}
	uc, r, src, _, _ := assemblyRig(t, before)
	registerService(t, uc, r, "register", "asm-1")
	src.resp = developmentResponse()
	registerService(t, uc, r, "register-again", "asm-1")
	for _, role := range r.st.states[testWorkID].Work.Roles {
		if role.DevelopmentStep != "" {
			t.Fatal("the existing configuration acquired the new behavior")
		}
	}
}

func TestDevelopmentBlockedPlanDoesNotAuthorizeChanges(t *testing.T) {
	r := developmentRig(t)
	r.developmentTurn(t, "lead", workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{{Goal: "Deliver", AssigneeID: work.CooperatorID}}})
	board := r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{{Goal: "Plan", Role: "analyst"}}})
	plan := r.developmentTurn(t, "analyst", workbridgev1.Action{Action: "submit", Text: "No project access", Evidence: []string{"blocked", "Missing repository"}})
	r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "accept_part", ItemID: plan.ID})
	if got := r.item(t, board.ID); got.State != work.ItemReady || len(got.DependsOn) != 1 {
		t.Fatalf("blocked plan spawned work %+v", got)
	}
	r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "submit", Text: "Missing repository"})
	snap, _ := r.st.states[testWorkID].AttemptSnapshot(r.execOf(t, board.ID))
	if !strings.Contains(snap.Context, "partial result") {
		t.Fatal("blocker absent from handover")
	}
}

func TestDevelopmentCooperatorCannotAssignVerificationBeforeAcceptance(t *testing.T) {
	r := developmentRig(t)
	r.developmentPlan(t)
	st := r.st.states[testWorkID]
	for _, it := range st.Items {
		if it.Role != "acceptor" {
			continue
		}
		_, _, _, err := st.Assign(work.AssignInput{CommandRef: "early", Origin: threadcore.OriginAgent, ActorID: work.CooperatorID, ItemID: it.ID, AssigneeID: "qa", ExpectedRevision: it.Revision})
		if work.RefusalCode(err) != work.CodeDevelopmentPacket {
			t.Fatalf("premature assignment %v", err)
		}
		return
	}
	t.Fatal("no verification task")
}

func TestDevelopmentDoesNotAdvanceOnUnsubstantiatedSuccess(t *testing.T) {
	r := developmentRig(t)
	board := r.developmentPlan(t)
	r.run(t)
	builds := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool {
		return it.Role == "executor" && it.State == work.ItemRunning
	})
	if len(builds) != 1 {
		t.Fatalf("want one build, got %d", len(builds))
	}
	id := builds[0].ID
	exec := r.execOf(t, id)
	out, err := r.report(t, exec, action(t, workbridgev1.Action{Action: "submit", Text: "Done"}))
	if err != nil || !out.Recorded || !out.Receipt.Applied {
		t.Fatalf("report: %+v %v", out, err)
	}
	if it := r.item(t, id); it.State != work.ItemReady || it.FailureReason != work.ReasonInvalidActionOutput {
		t.Fatalf("unsubstantiated result must be retried: %+v", it)
	}
	if it := r.item(t, board.ID); it.State != work.ItemWaiting {
		t.Fatalf("board advanced without evidence: %+v", it)
	}
	for _, attempt := range r.st.states[testWorkID].Attempts {
		if attempt.ExecutionRequestID == exec && (attempt.Result != nil || attempt.Outcome != work.OutcomeFailed) {
			t.Fatalf("invented success: %+v", attempt)
		}
	}
}
