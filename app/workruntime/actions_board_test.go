package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// boardRig builds the state of a work whose members bob and carol hold the role "member": the cooperator runs an attempt on
// its item c2 (returned as coopExec, schema coop1) and bob runs one on the task z of the person (memberExec).
func boardRig(t *testing.T) (r *rig, coopExec, memberExec string) {
	t.Helper()
	r = newRig()
	member := []string{"member"}
	s, _, _, err := work.State{}.RegisterWork(work.RegisterWorkInput{CommandRef: "reg", Origin: threadcore.OriginSystem, Work: work.Work{
		ID: testWorkID, OwnerID: "owner", RepresentativeID: "alice", ConfigRevision: "r1", Coop: true,
		Roles: []work.RoleSpec{{Key: "member"}},
		Participants: []work.Participant{
			{ID: "alice", AgentID: "agent-a"},
			{ID: "bob", AgentID: "agent-b", Roles: member, DefaultRole: "member"},
			{ID: "carol", AgentID: "agent-c", Roles: member, DefaultRole: "member"},
			{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator},
		},
		Limits: work.Limits{MaxParallelPerParticipant: 4, MaxAttempts: 3},
	}})
	if err != nil {
		t.Fatal(err)
	}
	step := func(next work.State, _ []work.Event, _ []work.Outgoing, err error) work.State {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	s = step(s.AcceptMessage(work.AcceptMessageInput{CommandRef: "m-x", Origin: threadcore.OriginHuman, ItemID: "x", MessageID: "m-x", AuthorID: "owner", Text: "t", AddressedTo: "alice"}))
	s = step(s.Schedule(work.ScheduleInput{CommandRef: "s1", Origin: threadcore.OriginSystem, ParticipantID: "alice", Attempts: []work.AttemptSlot{{AttemptID: "a1", ExecutionRequestID: "e1"}}}))
	s = step(s.Delegate(work.DelegateInput{CommandRef: "d1", Origin: threadcore.OriginAgent, ExecutionRequestID: "e1", ChildItemID: "c2", TargetID: work.CooperatorID, Goal: "organise x"}))
	s = step(s.Schedule(work.ScheduleInput{CommandRef: "s2", Origin: threadcore.OriginSystem, ParticipantID: work.CooperatorID, NowMs: 1_000, Attempts: []work.AttemptSlot{{AttemptID: "a2", ExecutionRequestID: "e2"}}}))
	s = step(s.AcceptMessage(work.AcceptMessageInput{CommandRef: "m-z", Origin: threadcore.OriginHuman, ItemID: "z", MessageID: "m-z", AuthorID: "owner", Text: "t", AddressedTo: "bob"}))
	s = step(s.Schedule(work.ScheduleInput{CommandRef: "s3", Origin: threadcore.OriginSystem, ParticipantID: "bob", Attempts: []work.AttemptSlot{{AttemptID: "a3", ExecutionRequestID: "e3"}}}))
	if snap, _ := s.AttemptSnapshot("e2"); snap.SchemaKind != work.SchemaKindCoop1 {
		t.Fatalf("the attempt of the cooperator has schema %q, want coop1", snap.SchemaKind)
	}
	r.st.states[testWorkID] = s
	return r, "e2", "e3"
}

func postToRole(t *testing.T) string {
	t.Helper()
	return action(t, workbridgev1.Action{
		Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{Goal: "fix the parser", AssigneeID: "", Role: "member"}},
	})
}

// TestTheCooperatorPostsATaskToARoleFromTheWire (IMPL-070, D-126): the delegate action of the cooperator with an empty
// assigneeId and a role, as the model writes it into the action JSON, puts a task into the queue of the role, with no
// executor; the same action from a member is refused and queues nothing.
func TestTheCooperatorPostsATaskToARoleFromTheWire(t *testing.T) {
	r, coopExec, _ := boardRig(t)
	out, err := r.report(t, coopExec, postToRole(t))
	if err != nil || !out.Receipt.Applied {
		t.Fatalf("post: applied=%v err=%v", out.Receipt.Applied, err)
	}
	queued := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.ParentID == "c2" })
	if len(queued) != 1 {
		t.Fatalf("children of c2 = %+v, want one", queued)
	}
	if got := queued[0]; got.State != work.ItemAccepted || got.AssigneeID != "" || got.Role != "member" || got.QueueRole != "member" || got.Goal != "fix the parser" {
		t.Fatalf("queued task = %+v, want an accepted task of role member with no executor", got)
	}
}

func TestAMemberCannotPostATaskToARoleFromTheWire(t *testing.T) {
	r, _, memberExec := boardRig(t)
	if _, err := r.report(t, memberExec, postToRole(t)); err != nil {
		t.Fatal(err)
	}
	st := r.st.states[testWorkID]
	if queued := itemsWhere(st, func(it work.Item) bool { return it.QueueRole != "" }); len(queued) != 0 {
		t.Fatalf("a member's post queued %+v", queued)
	}
	if it := r.item(t, "z"); it.FailureReason != work.ReasonInvalidActionOutput {
		t.Fatalf("the member's turn ended %s/%q, want an invalid action output", it.State, it.FailureReason)
	}
	if att := r.attemptOf(t, memberExec); att.RefusalCode != work.CodePostViaCooperator {
		t.Fatalf("the refused turn keeps the code %q, want %s", att.RefusalCode, work.CodePostViaCooperator)
	}
}
