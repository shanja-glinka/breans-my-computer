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

func TestProjectStopGatesDelayedLaunchAndLatePreparedResult(t *testing.T) {
	r := &nativeRig{dir: dataDir(t)}
	r.store = openStore(t, r.dir)
	t.Cleanup(func() { closeStore(t, r.store) })
	r.skills = workruntime.NewSkills(r.store).WithClock(testClock())
	w := work.Work{
		ID: workID, OwnerID: "owner", ConfigRevision: "native-config", RepresentativeID: "lead", Coop: true,
		Participants: []work.Participant{
			{ID: "lead", AgentID: "agent-lead", Roles: []string{"member"}, DefaultRole: "member"},
			{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator},
		},
		Roles: []work.RoleSpec{{Key: "member"}}, Limits: work.Limits{MaxParallelPerParticipant: 40, MaxAttempts: 3},
	}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RegisterWork(work.RegisterWorkInput{CommandRef: "native-register", Origin: threadcore.OriginSystem, Work: w})
	})
	if err := r.store.SetCoop(t.Context(), workID); err != nil {
		t.Fatal(err)
	}
	send := func(id, text string) work.State {
		return r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.AcceptMessage(work.AcceptMessageInput{
				CommandRef: "m-" + id, ItemID: id, MessageID: "source-" + id,
				AuthorID: "owner", Text: text, Origin: threadcore.OriginHuman,
			})
		})
	}
	for i := range 40 {
		body := "/проект обсудить\nDiscuss scope"
		if i == 0 {
			body = "/проект"
		}
		id := fmt.Sprint(i)
		send(id, body)
		r.start(t, "lead", "attempt-"+id, "execute-"+id)
	}
	bind := func(id string) workskillv1.Binding {
		return workskillv1.Binding{
			Ref:           workskillv1.AttemptRef{WorkID: workID, ExecutionRequestID: "execute-" + id},
			HostAttemptID: "host-" + id, HostFence: "fence", HostGeneration: 1,
		}
	}
	open := func(b workskillv1.Binding) error {
		_, err := r.skills.Open(t.Context(), b, ports.WorkParticipantSkillsVersionV1, ports.WorkParticipantSkillsV1())
		return err
	}
	r.binding = bind("39")
	if err := open(r.binding); err != nil {
		t.Fatal(err)
	}
	if res := r.prepare(t, "answer", workbridgev1.Action{Action: "submit", Text: "Should not reach owner", Evidence: []string{"report"}}); res.Status != workskillv1.StatusPending {
		t.Fatalf("cannot stage report: %+v", res)
	}
	state := send("halt", "/проект стоп")
	for _, id := range []string{"38", "39"} {
		if item, ok := state.Item(id); !ok || item.State != work.ItemRunning || !state.ExecutionStopped(id) {
			t.Fatalf("expected unswept running item %s", id)
		}
		if err := open(bind(id)); err == nil {
			t.Fatalf("launch %s admitted after stop", id)
		}
	}
	r.report(t, workstate.ExecutionSucceeded, "done", "")
	if item, _ := r.load(t).Item("39"); item.State != work.ItemStopped {
		t.Fatal("late success applied the staged report despite the recorded stop")
	}
	if r.load(t).Project.Finalized {
		t.Fatal("late report closed the paused project")
	}
	r.binding = bind("38")
	r.report(t, workstate.ExecutionFailed, "", "provider_limit:2026-12-17T15:40:00Z")
	if item, _ := r.load(t).Item("38"); item.State != work.ItemStopping || item.WaitReason != work.WaitExecutor {
		t.Fatal("a provider limit after stop lost the unknown effect")
	}
	send("resume", "/проект продолжить")
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.ConfirmStopped(work.ConfirmStoppedInput{
			CommandRef: "cancel-response", Origin: threadcore.OriginSystem, ExecutionRequestID: "execute-38",
		})
	})
	confirmed := r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.Reconcile(work.ReconcileInput{
			CommandRef: "verified", Origin: threadcore.OriginHuman, ItemID: "38", ActorID: s.Work.OwnerID,
			ExecutionRequestID: "execute-38", Finding: work.FindingNotHappened,
		})
	})
	if item, _ := confirmed.Item("38"); item.State != work.ItemStopped || item.WaitReason != "" {
		t.Fatal("explicitly reconciled stop did not finish")
	}
}
