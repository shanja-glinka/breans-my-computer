package worksqlite_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheHandoffOfAnAttemptSurvivesTheStore (IMPL-072, D-148): SetHandoff records that Core announced work_handoff_v1, a repeat changes nothing and a
// call without a work is refused; the handoff an attempt left is written with the attempt, replaced by a newer one and read back whole after a restart.
func TestTheHandoffOfAnAttemptSurvivesTheStore(t *testing.T) {
	ctx := context.Background()
	r := &nativeRig{dir: dataDir(t)}
	r.store = openStore(t, r.dir)
	w := work.Work{
		ID: workID, OwnerID: "owner", ConfigRevision: "handoff-config", RepresentativeID: "lead", Coop: true,
		Participants: []work.Participant{{ID: "lead", AgentID: "agent-lead", Roles: []string{"member"}, DefaultRole: "member"}, {ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator}},
		Roles:        []work.RoleSpec{{Key: "member"}}, Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 5, ContinuesPerItem: 5},
	}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RegisterWork(work.RegisterWorkInput{CommandRef: "handoff-register", Origin: threadcore.OriginSystem, Work: w})
	})
	if err := r.store.SetCoop(ctx, workID); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.store.Load(ctx, workID); st.Work.Handoff {
		t.Fatal("a new work has the handoff of Core")
	}
	for range 2 {
		if err := r.store.SetHandoff(ctx, workID); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.store.SetHandoff(ctx, ""); err == nil {
		t.Fatal("SetHandoff without a work id")
	}
	r.addTask(t, "task-1", "lead")
	r.start(t, "lead", "handoff-a1", "handoff-ex1")
	note := func(ref string, h work.Handoff) {
		r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.NoteHandoff(work.NoteHandoffInput{CommandRef: ref, Origin: threadcore.OriginAgent, ExecutionRequestID: "handoff-ex1", Handoff: h, NowMs: 5_000})
		})
	}
	// The largest text of the escapes JSON writes longest: a handoff at its bound of characters JSON escapes is stored.
	escaped := strings.Repeat("<\x01", work.MaxHandoffFieldBytes/2)
	note("handoff-0", work.Handoff{Done: escaped, Remaining: escaped, Next: strings.Repeat("\x02", work.MaxHandoffFieldBytes-100)})
	note("handoff-1", work.Handoff{Done: "first", Next: "n"})
	want := work.Handoff{Done: "Готово: парсер.", Remaining: "загрузчик", Next: "Write the loader.", Rejected: "regexp", Effects: "push?", Sources: []string{"a.go", "item task-1"}, AtMs: 5_000}
	note("handoff-2", want)
	closeStore(t, r.store)
	reopened := openStore(t, r.dir)
	defer closeStore(t, reopened)
	st, err := reopened.Load(ctx, workID)
	if err != nil || !st.Work.Handoff {
		t.Fatalf("after the restart: handoff flag %v, %v", st.Work.Handoff, err)
	}
	var got *work.Handoff
	for _, a := range st.Attempts {
		if a.ExecutionRequestID == "handoff-ex1" {
			got = a.Handoff
		}
	}
	if got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("handoff after the restart = %+v, want %+v", got, want)
	}
}
