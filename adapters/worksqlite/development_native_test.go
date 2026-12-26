package worksqlite_test

import (
	"fmt"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// A reboot between the two decisions cannot turn acceptance into implicit delegation.
func TestDevelopmentBoardAcrossNativeReopen(t *testing.T) {
	ctx := t.Context()
	r := &nativeRig{dir: dataDir(t)}
	r.store = openStore(t, r.dir)
	t.Cleanup(func() { closeStore(t, r.store) })
	w := work.Work{
		ID: workID, OwnerID: "owner", ConfigRevision: "dev-v1", RepresentativeID: "lead", Coop: true,
		Participants: []work.Participant{{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator}},
		Roles:        []work.RoleSpec{{Key: "lead"}, {Key: "analyst", DevelopmentStep: work.DevelopmentPlan}, {Key: "executor", DevelopmentStep: work.DevelopmentBuild, ReviewBy: "reviewer"}, {Key: "reviewer"}, {Key: "acceptor", DevelopmentStep: work.DevelopmentVerify}},
		Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 5, ContinuesPerItem: 5, MaxReviewRounds: 2},
	}
	for _, role := range w.Roles {
		w.Participants = append(w.Participants, work.Participant{ID: role.Key, AgentID: "agent-" + role.Key, Roles: []string{role.Key}, DefaultRole: role.Key})
	}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RegisterWork(work.RegisterWorkInput{CommandRef: "dev-register", Origin: threadcore.OriginSystem, Work: w})
	})
	if err := r.store.SetCoop(ctx, workID); err != nil {
		t.Fatal(err)
	}
	if err := r.store.SetHandoff(ctx, workID); err != nil {
		t.Fatal(err)
	}
	r.addTask(t, "root", "lead")
	var turn int
	act := func(who string, a workbridgev1.Action) work.State {
		t.Helper()
		turn++
		id := fmt.Sprintf("dev-%d", turn)
		r.start(t, who, "attempt-"+id, "exec-"+id)
		r.binding = workskillv1.Binding{Ref: workskillv1.AttemptRef{WorkID: workID, ExecutionRequestID: "exec-" + id}, HostAttemptID: "host-" + id, HostFence: "fence-" + id, HostGeneration: 1}
		r.skills = workruntime.NewSkills(r.store).WithClock(testClock())
		if _, err := r.skills.Open(ctx, r.binding, ports.WorkParticipantSkillsVersionV1, ports.WorkParticipantSkillsV1()); err != nil {
			t.Fatalf("open %s %s: %v", who, id, err)
		}
		if a.Action == workbridgev1.ActionAcceptPart {
			r.call(t, "read", workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "read", Operation: "read_result_packet", ItemID: a.ItemID})
		}
		if pending := r.prepare(t, id, a); pending.Status != workskillv1.StatusPending {
			t.Fatalf("%s %s: %+v", who, id, pending)
		}
		if err := r.skills.Close(ctx, r.binding); err != nil {
			t.Fatal(err)
		}
		if !r.report(t, workstate.ExecutionSucceeded, "native final", "").Recorded {
			t.Fatalf("not recorded: %s", id)
		}
		return r.load(t)
	}
	act("lead", workbridgev1.Action{
		Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{AssigneeID: work.CooperatorID, Goal: "Build x"}},
		Understanding: &workbridgev1.ActionUnderstanding{Summary: "I will build x.", DoneWhen: []string{"The original scenario works."}},
	})
	s := act(work.CooperatorID, workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{{Role: "analyst", Goal: "Plan x"}}})
	if len(s.Items) != 3 {
		t.Fatalf("want owner, board and plan, got %d", len(s.Items))
	}
	board, plan := s.Items[1].ID, s.Items[2].ID
	act("analyst", workbridgev1.Action{Action: "submit", Text: "Plan ready", Evidence: []string{"plan", `{"goal":"Add x","check":"go test ./x","files":["src/x"]}`}})
	s = act(work.CooperatorID, workbridgev1.Action{Action: "accept_part", ItemID: plan})
	posted := func(s work.State) []work.Item {
		var tasks []work.Item
		for _, it := range s.Items {
			if it.ParentID == board && !it.Kind.SelfClosing() {
				tasks = append(tasks, it)
			}
		}
		return tasks
	}
	if tasks := posted(s); len(tasks) != 1 || tasks[0].ID != plan || tasks[0].State != work.ItemDone {
		t.Fatalf("acceptance posted tasks or not recorded: %+v", tasks)
	}
	closeStore(t, r.store)
	r.store = openStore(t, r.dir)
	if tasks := posted(r.load(t)); len(tasks) != 1 || tasks[0].ID != plan || tasks[0].State != work.ItemDone {
		t.Fatal("recovery changed the accepted plan")
	}
	s = act(work.CooperatorID, workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{
		{Role: "executor", Goal: "Add x to src/x and run go test ./x", AfterItems: []string{plan}},
		{Role: "acceptor", Goal: "Check the entire original scenario", After: []int{0}, AfterItems: []string{plan}},
	}})
	tasks := posted(s)
	if len(tasks) != 3 || tasks[1].Role != "executor" || tasks[2].Role != "acceptor" {
		t.Fatalf("missing explicit assignment: %+v", tasks)
	}
	r.report(t, workstate.ExecutionSucceeded, "native final", "")
	if got := posted(r.load(t)); len(got) != 3 || got[2].ID != tasks[2].ID {
		t.Fatal("duplicate delegation after retry")
	}
}
