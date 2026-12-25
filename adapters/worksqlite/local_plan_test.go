package worksqlite_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestLocalRecurringPlanSharesBudgetAndCoalescesWhileTaskIsOpen(t *testing.T) {
	ctx := context.Background()
	clk := &timerTestClock{at: testClock().at}
	store, err := worksqlite.Open(ctx, dataDir(t), clk)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, store)
	local := work.Work{
		ID: "local-plans", OwnerID: "schedule-owner", ConfigRevision: "v1", LocalOnly: true, RepresentativeID: "author",
		Participants: []work.Participant{
			{ID: "author", AgentID: "native-agent", Roles: []string{"member"}, DefaultRole: "member"},
			{ID: "peer", AgentID: "peer-agent", Roles: []string{"member"}, DefaultRole: "member"},
		},
		Roles:  []work.RoleSpec{{Key: "member"}},
		Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1},
	}
	if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{
		CommandID: "register-local-plans", Origin: threadcore.OriginHuman, Work: local,
	}); err != nil {
		t.Fatal(err)
	}
	registerDutyTimerWork(t, store, "duty-plans", local.OwnerID)
	agent := workstate.LocalPlanActor{WorkID: local.ID, ParticipantID: "author", Digest: sha256.Sum256([]byte("planner"))}
	grants := workruntime.NewAgentPost(store)
	if err := grants.Grant(ctx, workruntime.AgentPostGrantRequest{
		WorkID: local.ID, OwnerID: local.OwnerID, ParticipantID: agent.ParticipantID,
		DigestHex: hex.EncodeToString(agent.Digest[:]), Recipients: []string{"peer"}, ScheduleOwn: true,
	}); err != nil {
		t.Fatal(err)
	}
	plans := workruntime.NewLocalPlans(store)
	first := clk.at.Add(time.Minute).Truncate(time.Millisecond)
	input := workv1.LocalPlanPayload{
		Action: "create", PlanID: "look", Kind: workstate.PlanRepeat, Text: "Check once per interval.",
		IntervalMinutes: 15, RunAt: first.Format(time.RFC3339Nano),
	}
	if _, err := plans.Handle(ctx, agent, "new-look", input); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < workstate.TimerPendingPerOwnerLimit; i++ {
		if _, err := store.ScheduleTimer(ctx, "duty-plans", fmt.Sprint(i), "test timer", clk.at.Add(time.Hour), clk.at); err != nil {
			t.Fatal(err)
		}
	}
	rejected := input
	rejected.PlanID = "budget-full"
	if _, err := plans.Handle(ctx, agent, "at-cap", rejected); !errors.Is(err, workstate.ErrTimerLimit) {
		t.Fatalf("local plan bypassed the owner's pending duty budget: %v", err)
	}
	if _, err := store.ScheduleTimer(ctx, "duty-plans", "at-cap", "test timer", clk.at.Add(time.Hour), clk.at); !errors.Is(err, workstate.ErrTimerLimit) {
		t.Fatalf("legacy timer bypassed the active agent plan: %v", err)
	}

	clk.at = first.Add(-time.Millisecond)
	if err := plans.Dispatch(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := store.Load(ctx, local.ID)
	if err != nil || len(state.Items) != 0 {
		t.Fatalf("plan ran before its due time: items=%d err=%v", len(state.Items), err)
	}
	clk.at = first
	changes := store.Changes()
	if err := plans.Dispatch(ctx); err != nil {
		t.Fatal(err)
	}
	if !notified(changes) {
		t.Fatal("dispatch committed a Work journal entry without waking its consumers")
	}
	clk.at = first.Add(46 * time.Minute)
	if err := plans.Dispatch(ctx); err != nil {
		t.Fatal(err)
	}
	if notified(changes) {
		t.Fatal("postponing the plan without a journal entry woke its consumers")
	}
	snapshot, err := plans.Handle(ctx, agent, "", workv1.LocalPlanPayload{Action: "get", PlanID: "look"})
	if err != nil || snapshot.Plans[0].RunCount != 1 {
		t.Fatalf("overlapping or catch-up task: %+v, %v", snapshot.Plans, err)
	}
	item := snapshot.Plans[0].LastItemID
	events, err := store.JournalEvents(ctx, local.ID, 1, 100)
	var scheduled int
	for _, event := range events {
		if strings.HasPrefix(event.CommandRef, "local-plan:") {
			scheduled++
			if event.Origin != string(threadcore.OriginSystem) || event.ItemID != item {
				t.Fatalf("plan journal event used the wrong origin or task: %+v", event)
			}
		}
	}
	if err != nil || scheduled != 2 {
		t.Fatalf("expected one accepted and one ready system event, count=%d, %v", scheduled, err)
	}
	updated := input
	updated.Action, updated.ExpectedVersion, updated.RunAt = "update", snapshot.Plans[0].Version, clk.at.Add(time.Hour).Format(time.RFC3339Nano)
	if response, err := plans.Handle(ctx, agent, "edit", updated); err != nil || response.Plans[0].RunCount != 1 || response.Plans[0].LastItemID != item {
		t.Fatalf("editing a plan lost its prior task: %+v, %v", response, err)
	}
	if err := grants.Revoke(ctx, local.ID, local.OwnerID, agent.ParticipantID); err != nil {
		t.Fatal(err)
	}
	if _, err := plans.Handle(ctx, agent, "replay-after-revoke", input); !errors.Is(err, workstate.ErrAgentPostUnauthorized) {
		t.Fatalf("revoked credential could still mutate plans: %v", err)
	}
	if _, err := store.ScheduleTimer(ctx, "duty-plans", "while-open", "test timer", clk.at.Add(time.Hour), clk.at); !errors.Is(err, workstate.ErrTimerLimit) {
		t.Fatalf("revoking a plan with ready work freed the reserved slot: %v", err)
	}
	stopped, _, err := store.Apply(ctx, local.ID, "stop-planned-task", "stop-any", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.Stop(work.StopInput{CommandRef: "stop-planned-task", Origin: threadcore.OriginHuman, ItemID: item, ActorID: local.OwnerID})
	})
	if err != nil || !stopped.Applied {
		t.Fatalf("owner could not close the planned task: %+v, %v", stopped, err)
	}
	if _, err := store.ScheduleTimer(ctx, "duty-plans", "freed", "test timer", clk.at.Add(time.Hour), clk.at); err != nil {
		t.Fatalf("closing the last task of a revoked plan did not release a slot: %v", err)
	}
}
