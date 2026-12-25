package worksqlite_test

import (
	"context"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheSessionOfATaskSurvivesTheStore (IMPL-072 A1): SetTaskSession turns the session on, an attempt started then is frozen with its key, and the key
// and the continuation the computer reported read back after a restart.
func TestTheSessionOfATaskSurvivesTheStore(t *testing.T) {
	ctx := context.Background()
	r := &nativeRig{dir: dataDir(t)}
	r.store = openStore(t, r.dir)
	w := work.Work{
		ID: workID, OwnerID: "owner", ConfigRevision: "ts-config", RepresentativeID: "lead", Coop: true,
		Participants: []work.Participant{{ID: "lead", AgentID: "agent-lead", Roles: []string{"member"}, DefaultRole: "member"}, {ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator}},
		Roles:        []work.RoleSpec{{Key: "member"}}, Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 5, ContinuesPerItem: 5},
	}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RegisterWork(work.RegisterWorkInput{CommandRef: "ts-register", Origin: threadcore.OriginSystem, Work: w})
	})
	for _, set := range []func(context.Context, string) error{r.store.SetCoop, r.store.SetTaskSession} {
		if err := set(ctx, workID); err != nil {
			t.Fatal(err)
		}
	}
	r.addTask(t, "task-1", "lead")
	r.start(t, "lead", "ts-a1", "ts-ex1")
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.NoteContinuation(work.NoteContinuationInput{CommandRef: "ts-cont", Origin: threadcore.OriginAgent, ExecutionRequestID: "ts-ex1", Outcome: work.ContinuationReconstructed})
	})
	// The budget of the session (IMPL-072 A2): the measured context, the policy and the mark of renew_session; the turn after the mark opens a new
	// session and is frozen with why.
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.NoteSessionUsage(work.NoteSessionUsageInput{CommandRef: "ts-usage", Origin: threadcore.OriginAgent, ExecutionRequestID: "ts-ex1", ContextTokens: 4242, OutputTokens: 777})
	})
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.Continue(work.ContinueInput{CommandRef: "ts-continue", Origin: threadcore.OriginAgent, ExecutionRequestID: "ts-ex1"})
	})
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		n := s
		n.Items = slices.Clone(s.Items)
		for i := range n.Items {
			if n.Items[i].ID == "task-1" {
				n.Items[i].RenewSession = true
				n.Items[i].Revision++
			}
		}
		n.Work.SessionPolicy = work.SessionOnLimitPause
		return n, nil, nil, nil
	})
	if mid, err := r.store.Load(ctx, workID); err != nil || mid.Work.SessionPolicy != work.SessionOnLimitPause {
		t.Fatalf("the policy is not kept: %q %v", mid.Work.SessionPolicy, err)
	} else if it, _ := mid.Item("task-1"); !it.RenewSession {
		t.Fatal("the mark of renew_session is not kept")
	}
	r.start(t, "lead", "ts-a2", "ts-ex2")
	closeStore(t, r.store)
	reopened := openStore(t, r.dir)
	defer closeStore(t, reopened)
	st, err := reopened.Load(ctx, workID)
	if err != nil || !st.Work.TaskSession {
		t.Fatalf("flag after the restart: %v %v", st.Work.TaskSession, err)
	}
	for _, a := range st.Attempts {
		if a.ExecutionRequestID == "ts-ex1" && (a.Snapshot.SessionKey != "ts-ts-a1" || a.Continuation != work.ContinuationReconstructed || a.ContextTokens != 4242 || a.OutputTokens != 777) {
			t.Fatalf("attempt after the restart: key %q, continuation %q, context %d, output %d", a.Snapshot.SessionKey, a.Continuation, a.ContextTokens, a.OutputTokens)
		}
		if a.ExecutionRequestID == "ts-ex2" && (a.Snapshot.SessionKey != "ts-ts-a2" || a.Snapshot.SessionRenewed != work.SessionRenewedRequested) {
			t.Fatalf("the renewed turn after the restart: %+v", a.Snapshot)
		}
	}
	if it, _ := st.Item("task-1"); it.RenewSession || st.Work.SessionPolicy != work.SessionOnLimitPause {
		t.Fatalf("after the restart: mark %v, policy %q", it.RenewSession, st.Work.SessionPolicy)
	}
}
