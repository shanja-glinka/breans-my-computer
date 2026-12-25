package worksqlite_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	chatapp "github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localchat"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/localchat"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestRecurringChatPlanSharesOwnerBudgetAndWaitsForPreviousTurn(t *testing.T) {
	ctx := t.Context()
	clock := &timerTestClock{at: testClock().at.Truncate(time.Millisecond)}
	store, err := worksqlite.Open(ctx, dataDir(t), clock)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, store)
	const owner = "chat-plan-owner"
	planner, actor := seedChatPlan(t, store, owner)
	registerDutyTimerWork(t, store, "chat-plan-duty-cap", owner)
	first := clock.at.Add(time.Minute)
	repeat := chatapp.PlanRequest{Action: "create", RunAt: first.Format(time.RFC3339Nano), Plan: localchat.Plan{
		ID: "repeat-plan", Kind: "repeat", Text: "Check the recurring Chat topic.", IntervalMinutes: 15,
	}}
	if _, err := planner.Plan(ctx, actor, "create-repeat", repeat); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < workstate.TimerPendingPerOwnerLimit; i++ {
		if _, err := store.ScheduleTimer(ctx, "chat-plan-duty-cap", "duty-"+strconv.Itoa(i), "other surface timer", clock.at.Add(time.Hour), clock.at); err != nil {
			t.Fatal(err)
		}
	}
	rejected := repeat
	rejected.Plan.ID = "over-cap"
	if _, err := planner.Plan(ctx, actor, "over-cap", rejected); !errors.Is(err, localchat.ErrPlanLimit) {
		t.Fatalf("Chat plan bypassed shared owner schedule allowance: %v", err)
	}
	if _, err := store.ScheduleTimer(ctx, "chat-plan-duty-cap", "over-cap", "other surface timer", clock.at.Add(time.Hour), clock.at); !errors.Is(err, workstate.ErrTimerLimit) {
		t.Fatalf("Work timer bypassed the Chat plan at cap: %v", err)
	}

	clock.at = first
	turn := onlyChatPlannedTurn(ctx, t, planner, actor)
	claim, err := planner.Claim(ctx, actor, "first-lease", turn.ID)
	if err != nil || !claim.Active {
		t.Fatalf("claim initial Chat plan turn: %+v %v", claim, err)
	}
	clock.at = clock.at.Add(localchat.TurnLease + time.Millisecond)
	if _, err := planner.Complete(ctx, actor, "expired-finish", localchat.Completion{TurnID: turn.ID, LeaseID: claim.LeaseID}); !errors.Is(err, localchat.ErrTurnUnavailable) {
		t.Fatalf("an expired lease could still complete a Chat turn: %v", err)
	}
	if replay, err := planner.Claim(ctx, actor, "first-lease", turn.ID); err != nil || !replay.Replayed || replay.Active || replay.Goal != "" {
		t.Fatalf("expired lease replay reopened a prompt: %+v %v", replay, err)
	}
	clock.at = first.Add(15 * time.Minute)
	if got := onlyChatPlannedTurn(ctx, t, planner, actor); got.ID != turn.ID {
		t.Fatalf("an open due turn was replaced by another recurrence: %+v", got)
	}
	p := readSeededChatPlan(ctx, t, planner, actor, repeat.Plan.ID)
	if p.RunCount != 1 || p.LastTurnID != turn.ID || p.NextAtMS <= clock.at.UnixMilli() {
		t.Fatalf("overlap was not deferred: %+v", p)
	}
	claim, err = planner.Claim(ctx, actor, "renewed-lease", turn.ID)
	if err != nil || !claim.Active {
		t.Fatalf("expired turn was not claimable again: %+v %v", claim, err)
	}
	if _, err := planner.Complete(ctx, actor, "renewed-finish", localchat.Completion{TurnID: turn.ID, LeaseID: claim.LeaseID}); err != nil {
		t.Fatal(err)
	}
	clock.at = time.UnixMilli(p.NextAtMS)
	if second := onlyChatPlannedTurn(ctx, t, planner, actor); second.ID == turn.ID {
		t.Fatal("the next recurrence reused the preceding turn")
	}
	if p := readSeededChatPlan(ctx, t, planner, actor, repeat.Plan.ID); p.RunCount != 2 {
		t.Fatalf("the completed previous turn did not release a new recurrence: %+v", p)
	}
}

func seedChatPlan(t *testing.T, store *worksqlite.Store, ownerID string) (*chatapp.Service, localchat.Principal) {
	t.Helper()
	ctx := t.Context()
	const source = "chat-repeat-source"
	const creator = "creator"
	w := work.Work{
		ID: source, OwnerID: ownerID, ConfigRevision: "v1", LocalOnly: true, RepresentativeID: creator,
		Participants: []work.Participant{{ID: creator, AgentID: "factory-agent", Roles: []string{"member"}, DefaultRole: "member"}},
		Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1},
	}
	if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{CommandID: "new-source", Origin: threadcore.OriginHuman, Work: w}); err != nil {
		t.Fatal(err)
	}
	factory := workruntime.NewAgentPost(store)
	factoryDigest := sha256.Sum256([]byte("chat-factory"))
	if err := factory.Grant(ctx, workruntime.AgentPostGrantRequest{
		WorkID: source, OwnerID: ownerID, ParticipantID: creator, DigestHex: hex.EncodeToString(factoryDigest[:]), CreateAgents: 2, CreateChats: 1,
	}); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, name := range []string{"agent-a", "agent-b"} {
		def, err := factory.CreateLocal(ctx, workruntime.AgentFactoryRequest{
			WorkID: source, ParticipantID: creator, CommandID: name,
			Credential: factoryDigest, Kind: workstate.FactoryAgent, Name: name,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, def.ID)
	}
	chat := chatapp.New(store)
	fresh, err := chat.Create(ctx, localchat.FactoryScope{WorkID: source, ParticipantID: creator, Digest: factoryDigest}, "direct-chat",
		localchat.Draft{Kind: localchat.Direct, AgentIDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	actor := localchat.Principal{ChatID: fresh.ChatID, AgentID: ids[0], Digest: sha256.Sum256([]byte("chat-planner"))}
	grant := localchat.Grant{Principal: actor, ExecuteOwnTurns: true, ScheduleOwn: true}
	if err := chat.Grant(ctx, ownerID, grant); err != nil {
		t.Fatal(err)
	}
	return chat, actor
}

func onlyChatPlannedTurn(ctx context.Context, t *testing.T, planner *chatapp.Service, actor localchat.Principal) localchat.ReadyTurn {
	t.Helper()
	if err := planner.Dispatch(ctx); err != nil {
		t.Fatal(err)
	}
	ready, err := planner.Ready(ctx, actor)
	if err != nil || len(ready) != 1 || ready[0].Kind != "plan" {
		t.Fatalf("expected one ready Chat plan: %+v %v", ready, err)
	}
	return ready[0]
}

func readSeededChatPlan(ctx context.Context, t *testing.T, planner *chatapp.Service, actor localchat.Principal, id string) localchat.Plan {
	t.Helper()
	ans, err := planner.Plan(ctx, actor, "", chatapp.PlanRequest{Action: "get", Plan: localchat.Plan{ID: id}})
	if err != nil || len(ans.Plans) != 1 {
		t.Fatalf("read Chat plan: %+v %v", ans, err)
	}
	return ans.Plans[0]
}
