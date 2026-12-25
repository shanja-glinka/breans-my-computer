package main

import (
	"context"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localchatv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

func TestInstalledNativeChatSchedulesDirectAndGroupTurns(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	stopCore := startStandalonePlanCore(ctx, t, cfg)
	registerLocalCoordinationFixture(ctx, t, dir, "chat-plan-factory")
	factory := nativeTestMember(ctx, t, dir, "chat-plan-factory", "lead", "plans-factory.json", "--create-agents", "3", "--create-chats", "2")
	ids := localChatAgents(ctx, t, factory, "a", "b", "c")
	direct := chatMutation(ctx, t, factory, "work_agent_create_chat", newChat("direct", "make-direct", ids[:2]), "").Created.ChatID
	group := chatMutation(ctx, t, factory, "work_agent_create_chat", newChat("group", "make-group", ids), "").Created.ChatID
	planner := openLocalChatClient(ctx, t, dir, direct, ids[0], "direct-planner.json", "--recipients", ids[1], "--execute-own-turns", "--schedule-own")
	receiver := openLocalChatClient(ctx, t, dir, direct, ids[1], "direct-receiver.json", "--read-history")
	groupAgent := openLocalChatClient(ctx, t, dir, group, ids[0], "group-planner.json", "--execute-own-turns", "--schedule-own")
	observer := openLocalChatClient(ctx, t, dir, group, ids[2], "group-observer.json", "--execute-own-turns")
	runAt := time.Now().Add(2 * time.Second).UTC().Truncate(time.Millisecond)
	once := map[string]any{
		"action": "create", "plan_id": "daily-check", "command_id": "daily-check", "kind": "once",
		"run_at": runAt.Format(time.RFC3339Nano), "text": "Check the planned topic in the direct Chat.", "reply_to_agent": ids[1],
	}
	if accepted := chatPlanMutation(ctx, t, planner, once, ""); accepted.Plans[0].Status != "active" || accepted.Plans[0].Version != 1 {
		t.Fatalf("direct Chat did not accept a one-time self-plan: %+v", accepted)
	}
	stopCore()
	_ = startStandalonePlanCore(ctx, t, cfg)
	if replay := chatPlanMutation(ctx, t, planner, once, ""); !replay.Replayed {
		t.Fatal("schedule creation did not replay after restarting the installed core")
	}
	ready := readNativeChatWait(t, <-waitNativeChatAsync(ctx, planner))
	if len(ready) != 1 || ready[0].Kind != "plan" {
		t.Fatalf("single due plan did not appear in the direct Chat: %+v", ready)
	}
	claim := chatMutation(ctx, t, planner, "chat_agent_claim", map[string]any{"request_id": "planned-claim", "turn_id": ready[0].ID}, "").Claim
	if !claim.Active || claim.Goal != once["text"] {
		t.Fatalf("self-scheduled Chat claim has a different goal: %+v", claim)
	}
	if messages := localChatHistory(ctx, t, receiver, 0, 20).Messages; len(messages) != 0 {
		t.Fatalf("a scheduled turn fabricated an agent message: %+v", messages)
	}
	chatMutation(ctx, t, planner, "chat_agent_complete", map[string]any{"request_id": "planned-reply", "turn_id": claim.TurnID, "lease_id": claim.LeaseID, "text": "The planned check is complete."}, "")
	if messages := localChatHistory(ctx, t, receiver, 0, 20).Messages; len(messages) != 1 || messages[0].SenderID != ids[0] {
		t.Fatalf("scheduled Chat reply was not attributed to the actual agent: %+v", messages)
	}

	event := map[string]any{"action": "create", "plan_id": "check-event", "command_id": "set-event", "kind": "event", "event_key": "mail.ready", "text": "Inspect the new group event."}
	p := chatPlanMutation(ctx, t, groupAgent, event, "").Plans[0]
	p = chatPlanMutation(ctx, t, groupAgent, map[string]any{"action": "pause", "plan_id": p.ID, "expected_version": p.Version, "command_id": "pause"}, "").Plans[0]
	fire := func(id string) {
		t.Helper()
		requireAgentCLI(ctx, t, "chat-plan-event", "--chat", group, "--owner", "owner", "--key", "mail.ready", "--event-id", id)
	}
	fire("lost-while-paused")
	chatPlanMutation(ctx, t, groupAgent, map[string]any{"action": "resume", "plan_id": p.ID, "expected_version": p.Version, "command_id": "resume"}, "")
	fire("lost-while-paused")
	if after := chatPlanRead(ctx, t, groupAgent, p.ID); after.NextAtMS != 0 || after.RunCount != 0 {
		t.Fatalf("replayed event from a paused interval armed an active group plan: %+v", after)
	}
	fire("first-live-event")
	fire("first-live-event")
	ready = readNativeChatWait(t, <-waitNativeChatAsync(ctx, groupAgent))
	if len(ready) != 1 || ready[0].Kind != "plan" || len(nativeChatReady(ctx, t, observer)) != 0 {
		t.Fatalf("group plan was not materialized exactly once for its owner: %+v", ready)
	}
	groupClaim := chatMutation(ctx, t, groupAgent, "chat_agent_claim", map[string]any{"request_id": "group-claim", "turn_id": ready[0].ID}, "").Claim
	if current := chatPlanRead(ctx, t, groupAgent, p.ID); current.RunCount != 1 || current.LastTurnID != groupClaim.TurnID {
		t.Fatalf("group event has wrong plan receipt: %+v", current)
	}
	p = chatPlanRead(ctx, t, groupAgent, p.ID)
	chatPlanMutation(ctx, t, groupAgent, map[string]any{"action": "stop", "plan_id": p.ID, "expected_version": p.Version, "command_id": "stop"}, "")
	chatMutation(ctx, t, groupAgent, "chat_agent_complete", map[string]any{"request_id": "after-stop", "turn_id": groupClaim.TurnID, "lease_id": groupClaim.LeaseID}, localchatv1.CodeTurnUnavailable)
	event["plan_id"], event["command_id"] = "revocable-plan", "create-revocable"
	chatPlanMutation(ctx, t, groupAgent, event, "")
	fire("revoke-event")
	ready = readNativeChatWait(t, <-waitNativeChatAsync(ctx, groupAgent))
	if len(ready) != 1 {
		t.Fatalf("revocable plan did not become ready: %+v", ready)
	}
	requireAgentCLI(ctx, t, "chat-grant", "revoke", "--chat", group, "--owner", "owner", "--agent", ids[0])
	chatMutation(ctx, t, groupAgent, "chat_agent_claim", map[string]any{"request_id": "after-revoke", "turn_id": ready[0].ID}, workv1.CodeUnauthorized)
	rotated := openLocalChatClient(ctx, t, dir, group, ids[0], "planner-rotated.json", "--execute-own-turns", "--schedule-own")
	if n := len(nativeChatReady(ctx, t, rotated)); n != 0 {
		t.Fatalf("a fresh grant inherited %d turns from a withdrawn plan", n)
	}
}

func chatPlanMutation(ctx context.Context, t *testing.T, client *mcp.ClientSession, args map[string]any, code string) *localchatv1.Plans {
	t.Helper()
	answer := chatMutation(ctx, t, client, "chat_agent_plan", args, code)
	if code != "" {
		return nil
	}
	if answer.Plans == nil || len(answer.Plans.Plans) != 1 {
		t.Fatalf("mutation did not return one Chat plan: %+v", answer)
	}
	return answer.Plans
}

func chatPlanRead(ctx context.Context, t *testing.T, client *mcp.ClientSession, id string) localchatv1.Plan {
	t.Helper()
	var answer workv1.Response
	localCoordinationTool(ctx, t, client, "chat_agent_plan", map[string]any{"action": "get", "plan_id": id}, false, &answer)
	if answer.LocalChat == nil || answer.LocalChat.Plans == nil || len(answer.LocalChat.Plans.Plans) != 1 {
		t.Fatalf("did not load the requested Chat plan: %+v", answer)
	}
	return answer.LocalChat.Plans.Plans[0]
}
