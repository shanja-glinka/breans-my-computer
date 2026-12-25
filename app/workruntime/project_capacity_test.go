package workruntime

import (
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type projectCapacityRig struct {
	*rig
	clock *stepClock
}

func (p projectCapacityRig) start(t *testing.T, who string) work.Item {
	t.Helper()
	_, err := p.sched.Execute(t.Context(), ScheduleRequest{WorkID: testWorkID, Origin: threadcore.OriginSystem, ParticipantID: who})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := p.deliver.Execute(t.Context()); err != nil || len(res.Failed) != 0 {
		t.Fatalf("delivery: %+v %v", res.Failed, err)
	}
	active := itemsWhere(p.st.states[testWorkID], func(it work.Item) bool { return it.State == work.ItemRunning && it.AssigneeID == who })
	if len(active) != 1 {
		for _, it := range p.st.states[testWorkID].Items {
			t.Log(it.ID, it.State, it.AssigneeID, it.QueueRole, it.WaitReason, it.FailureReason)
		}
		t.Fatalf("wanted one running item for %s", who)
	}
	return active[0]
}

func (p projectCapacityRig) turn(t *testing.T, who string, act workbridgev1.Action) work.Item {
	t.Helper()
	it := p.start(t, who)
	req := p.execOf(t, it.ID)
	result, err := p.report(t, req, action(t, act))
	if err != nil || !result.Recorded || p.item(t, it.ID).FailureReason == "invalid_action_output" {
		t.Fatalf("record %s for %s: %+v %v", act.Action, who, result, err)
	}
	return it
}

func (p projectCapacityRig) tick(t *testing.T) {
	t.Helper()
	tick := NewTick(p.st, p.ids, p.clock)
	for range 8 {
		if !p.st.states[testWorkID].Due(p.clock.now.UnixMilli()) {
			return
		}
		if _, err := tick.Execute(t.Context(), testWorkID); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("tick did not settle")
}

func projectReadyForTwoAuthors(t *testing.T) projectCapacityRig {
	t.Helper()
	uc, r, _, _, _ := assemblyRig(t, developmentResponse())
	registerService(t, uc, r, "register", "asm-1")
	st := r.st.states[testWorkID]
	st.Work.Coop = true
	r.st.states[testWorkID] = st
	clock := &stepClock{now: time.Date(2026, 11, 5, 15, 0, 0, 0, time.UTC)}
	r.sched.WithClock(clock)
	r.results.WithClock(clock)
	p := projectCapacityRig{r, clock}
	in := work.AcceptMessageInput{ItemID: "start", MessageID: "original", AuthorID: "owner", Text: "/проект конечный +кооператор\n- Ship both modules"}
	if out, err := r.command(t, "send", "owner", threadcore.OriginHuman, in); err != nil || !out.Receipt.Applied {
		t.Fatalf("send: %v", err)
	}
	p.turn(t, work.CooperatorID, workbridgev1.Action{Action: "submit", Text: "Two modules", Evidence: []string{"route", `{"numbers":[1],"title":"Both modules","reason":"One acceptance"}`}})
	p.tick(t)
	p.turn(t, "lead", workbridgev1.Action{Action: "submit", Text: "Planning", Evidence: []string{"report"}})
	p.turn(t, work.CooperatorID, workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{{Goal: "Plan", Role: "analyst"}}})
	plan := p.turn(t, "analysis", workbridgev1.Action{Action: "submit", Text: "Plan ready", Evidence: []string{
		"plan",
		`{"goal":"Add x","check":"go test ./x","files":["src/x"]}`, `{"goal":"Add y","check":"go test ./y","files":["src/y"]}`,
	}})
	p.turn(t, work.CooperatorID, workbridgev1.Action{Action: "accept_part", ItemID: plan.ID})
	p.turn(t, work.CooperatorID, workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{
		{Goal: developmentAssignment, Role: "executor", AfterItems: []string{plan.ID}},
		{Goal: "Implement y in src/y and check with go test ./y", Role: "executor", AfterItems: []string{plan.ID}},
		{Goal: "Check both modules", Role: "acceptor", After: []int{0, 1}, AfterItems: []string{plan.ID}},
	}})
	return p
}

func (p projectCapacityRig) fail(t *testing.T, it work.Item, reason string) {
	t.Helper()
	report := workstate.ExecutionReport{ExecutionRequestID: p.execOf(t, it.ID), Status: workstate.ExecutionFailed, Reason: reason}
	for i := range 2 {
		res, err := p.results.Execute(t.Context(), ResultRequest{WorkID: testWorkID, Report: report})
		if err != nil || res.Receipt.Replayed != (i == 1) {
			t.Fatalf("record duplicate %s: %+v %v", reason, res, err)
		}
	}
}

func TestProjectUnavailableWorkerHandsOffOnlyToAnotherApprovedDeveloper(t *testing.T) {
	p := projectReadyForTwoAuthors(t)
	first := p.start(t, "dev")
	p.fail(t, first, "worker_unavailable")
	if it := p.item(t, first.ID); it.QueueRole != first.Role || it.AssigneeID != "" || it.Attempts != 0 {
		t.Fatal("the absent worker consumed the implementation budget or retained the task")
	}
	replacement := p.start(t, "dev2")
	if replacement.ID != first.ID || replacement.Role != first.Role || replacement.Goal != first.Goal || replacement.Generation <= first.Generation {
		t.Fatal("the second developer lost the original plan or attempt boundary")
	}
	if out, err := p.report(t, p.execOf(t, first.ID), action(t, workbridgev1.Action{Action: "submit", Text: "X ready", Evidence: []string{"checked", "go test ./x passed"}})); err != nil || !out.Recorded {
		t.Fatalf("replacement result: %+v %v", out, err)
	}
	rev := p.start(t, "rev")
	if rev.ReviewOf != first.ID || rev.AssigneeID == replacement.AssigneeID {
		t.Fatal("handoff bypassed independent review")
	}
	second := p.start(t, "dev2")
	if second.ID == first.ID || !strings.Contains(second.Goal, "src/y") {
		t.Fatal("the unavailable developer was picked again on the same board")
	}
}

func TestProjectProviderLimitDoesNotBlockAnotherParticipant(t *testing.T) {
	p := projectReadyForTwoAuthors(t)
	first := p.start(t, "dev")
	p.fail(t, first, "provider_limit:2026-11-05T15:40:00Z")
	s := p.st.states[testWorkID]
	if s.Hold != nil || len(s.Project.ProviderHolds) != 1 || s.Project.ProviderHolds[0].ParticipantID != "dev" ||
		p.item(t, first.ID).WaitReason != work.WaitExecutor || p.item(t, first.ID).Attempts != 0 {
		t.Fatal("the provider limit lost its scope or the pending reconciliation")
	}
	p.tick(t)
	other := p.start(t, "dev2")
	if !strings.Contains(other.Goal, "src/y") || other.ID == first.ID {
		t.Fatal("independent implementation did not start or repeated an unknown effect")
	}
	notice := p.start(t, "lead")
	snapshot, _ := p.st.states[testWorkID].AttemptSnapshot(p.execOf(t, notice.ID))
	if !strings.Contains(snapshot.Context, "Provider limit for participant dev") || !strings.Contains(snapshot.Context, "executor") {
		t.Fatal("coordinator missed the limit or the unresolved effect")
	}
	p.clock.now = p.clock.now.Add(41 * time.Minute)
	p.tick(t)
	if len(p.st.states[testWorkID].Project.ProviderHolds) != 0 || p.item(t, first.ID).WaitReason != work.WaitExecutor {
		t.Fatal("the login reset must not clear an unconfirmed external effect")
	}
}
