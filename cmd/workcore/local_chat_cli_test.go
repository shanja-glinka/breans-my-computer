package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localchatv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	port "github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/localchat"
)

func TestInstalledNativeChatStaysIndependentAndScopedAfterRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	_, closeCore := openAgentPostTestCore(ctx, t, dir, cfg)
	const source = "chat-source"
	registerLocalCoordinationFixture(ctx, t, dir, source)
	factory := nativeTestMember(ctx, t, dir, source, "lead", "chat-factory.json", "--create-agents", "4", "--create-chats", "2")
	otherFactory := nativeTestMember(ctx, t, dir, source, "first", "foreign-chat-factory.json", "--create-agents", "1")
	ids := localChatAgents(ctx, t, factory, "a", "b", "c", "d")
	foreign := localChatAgents(ctx, t, otherFactory, "foreign")[0]
	chatMutation(ctx, t, factory, "work_agent_create_chat", newChat("direct", "foreign-roster", []string{ids[0], foreign}), workv1.CodeUnauthorized)
	chatMutation(ctx, t, factory, "work_agent_create_chat", newChat("direct", "bad-direct", ids[:3]), workv1.CodeInvalidRequest)
	pairArgs := newChat("direct", "new-pair", ids[:2])
	pair := chatMutation(ctx, t, factory, "work_agent_create_chat", pairArgs, "").Created
	group := chatMutation(ctx, t, factory, "work_agent_create_chat", newChat("group", "new-group", ids), "").Created
	if pair == nil || group == nil || pair.ChatID == group.ChatID || pair.Kind != "direct" || group.Kind != "group" {
		t.Fatalf("factory did not create distinct direct and group Chat identities: %+v %+v", pair, group)
	}
	chatMutation(ctx, t, factory, "work_agent_create_chat", newChat("group", "quota-exceeded", ids), localchatv1.CodeCreationLimit)

	pairA := openLocalChatClient(ctx, t, dir, pair.ChatID, ids[0], "pair-a.json", "--recipients", ids[1], "--read-history")
	pairB := openLocalChatClient(ctx, t, dir, pair.ChatID, ids[1], "pair-b.json", "--recipients", ids[0], "--read-history")
	assertLocalChatTools(ctx, t, pairA)
	localChatPost(ctx, t, pairA, map[string]any{"command_id": "hello", "recipient_id": ids[1], "text": "Hello in direct Chat."}, "")
	localChatPost(ctx, t, pairB, map[string]any{"command_id": "reply", "recipient_id": ids[0], "text": "Hello from the second native client."}, "")
	if history := localChatHistory(ctx, t, pairA, 0, 20); len(history.Messages) != 2 || history.Messages[1].SenderID != ids[1] {
		t.Fatalf("two native agents did not exchange attributed direct Chat posts: %+v", history)
	}
	groupA := openLocalChatClient(ctx, t, dir, group.ChatID, ids[0], "group-a.json",
		"--recipients", ids[1]+","+ids[2], "--broadcast", "--read-history", "--request-recipient", ids[1])
	groupB := openLocalChatClient(ctx, t, dir, group.ChatID, ids[1], "group-b.json", "--read-history")
	groupC := openLocalChatClient(ctx, t, dir, group.ChatID, ids[2], "group-c.json", "--read-history")
	groupD := openLocalChatClient(ctx, t, dir, group.ChatID, ids[3], "group-d.json", "--read-history")
	localChatPost(ctx, t, groupA, map[string]any{"command_id": "private", "recipient_id": ids[1], "text": "Only B should see this."}, "")
	broadcast := map[string]any{"command_id": "broadcast", "broadcast": true, "text": "A note for the permitted group recipients."}
	note := localChatPost(ctx, t, groupA, broadcast, "")
	request := localChatPost(ctx, t, groupA, map[string]any{"command_id": "ask", "recipient_id": ids[1], "request": true, "text": "Please check the question."}, "")
	if note.TurnID != "" || request.TurnID == "" {
		t.Fatalf("broadcast note and addressed request were not distinguished: note=%+v request=%+v", note, request)
	}
	localChatPost(ctx, t, groupA, map[string]any{"command_id": "bad-request", "recipient_id": ids[2], "request": true, "text": "No request grant."}, workv1.CodeUnauthorized)
	localChatPost(ctx, t, groupA, map[string]any{"command_id": "bad-broadcast", "broadcast": true, "request": true, "text": "No broadcast request."}, workv1.CodeInvalidRequest)
	localChatPost(ctx, t, groupA, map[string]any{"command_id": "bad-address", "recipient_id": ids[3], "text": "Outside grant."}, workv1.CodeUnauthorized)
	if visible := localChatHistory(ctx, t, groupC, 0, 20); len(visible.Messages) != 1 || visible.Messages[0].Seq != note.Seq || visible.Messages[0].Request {
		t.Fatalf("group C saw other members' addressed messages or missed its permitted broadcast: %+v", visible)
	}
	if visible := localChatHistory(ctx, t, groupD, 0, 20); len(visible.Messages) != 0 {
		t.Fatalf("group broadcast widened to an ungranted agent: %+v", visible)
	}
	assertChatActorCannotBeOverridden(ctx, t, cfg, filepath.Join(dir, "group-a.json"), group.ChatID, ids[1])
	assertChatOwnerCannotBeOverridden(ctx, t, cfg, group.ChatID, ids[1])

	firstPage := localChatHistory(ctx, t, groupB, 0, 1)
	if len(firstPage.Messages) != 1 || !firstPage.HasMore || firstPage.Messages[0].Text != "Only B should see this." {
		t.Fatalf("wrong initial addressed history page: %+v", firstPage)
	}
	closeCore()
	store, _ := openAgentPostTestCore(ctx, t, dir, cfg)
	if again := chatMutation(ctx, t, factory, "work_agent_create_chat", pairArgs, "").Created; !again.Replayed || again.ChatID != pair.ChatID {
		t.Fatalf("creation changed across restart: %+v", again)
	}
	if again := localChatPost(ctx, t, groupA, broadcast, ""); !again.Replayed || again.Seq != note.Seq || again.TurnID != "" {
		t.Fatalf("broadcast replay changed across restart: %+v", again)
	}
	page := localChatHistory(ctx, t, groupB, firstPage.NextAfter, 20)
	if len(page.Messages) != 2 || page.Messages[0].Seq != note.Seq || page.Messages[1].TurnID != request.TurnID || !page.Messages[1].Request {
		t.Fatalf("persisted inbox cursor did not resume through the ready turn: %+v", page)
	}
	broadcast["text"] = "Different text under existing id."
	localChatPost(ctx, t, groupA, broadcast, workv1.CodeFingerprintMismatch)
	requireAgentCLI(ctx, t, "chat-grant", "revoke", "--chat", group.ChatID, "--owner", "owner", "--agent", ids[0])
	localChatPost(ctx, t, groupA, map[string]any{"command_id": "after-revoke", "recipient_id": ids[1], "text": "Retired grant."}, workv1.CodeUnauthorized)
	if after := localChatHistory(ctx, t, pairB, 0, 20); len(after.Messages) != 2 {
		t.Fatalf("revocation affected a separate local Chat: %+v", after)
	}
	if pending, err := store.Pending(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("independent local Chat created a Core outbox entry: pending=%d err=%v", len(pending), err)
	}
	works, err := store.Works(ctx)
	if err != nil || len(works) != 1 || works[0] != source {
		t.Fatalf("local Chat created a Work: %v %v", works, err)
	}
}

func TestLocalChatCreationQuotaAcrossDifferentNativeFactoryGrants(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	openAgentPostTestCore(ctx, t, dir, cfg)
	const sourceA = "first-chat-factory"
	const sourceB = "second-chat-factory"
	registerLocalCoordinationFixture(ctx, t, dir, sourceA)
	registerLocalFixture(ctx, t, dir, workv1.WorkConfig{
		ID: sourceB, OwnerID: "another-owner", RepresentativeID: "lead", LocalOnly: true, ConfigRevision: "v1",
		Participants: []workv1.Participant{{ID: "lead", AgentID: "other-owner-agent", Roles: []string{"worker"}, DefaultRole: "worker"}},
		Limits:       workv1.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1},
	})
	a := nativeTestMember(ctx, t, dir, sourceA, "lead", "a-quota.json", "--create-agents", "2", "--create-chats", "10")
	b := nativeTestMember(ctx, t, dir, sourceB, "lead", "b-quota.json", "--create-agents", "2", "--create-chats", "10")
	membersA := localChatAgents(ctx, t, a, "a", "b")
	membersB := localChatAgents(ctx, t, b, "a", "b")
	for i := range port.InstallCreationLimit {
		ref := "chat-" + strconv.Itoa(i)
		chatMutation(ctx, t, a, "work_agent_create_chat", newChat("direct", ref, membersA), "")
	}
	chatMutation(ctx, t, b, "work_agent_create_chat", newChat("direct", "outside-aggregate", membersB), localchatv1.CodeCreationLimit)
	if again := chatMutation(ctx, t, a, "work_agent_create_chat", newChat("direct", "chat-0", membersA), "").Created; !again.Replayed {
		t.Fatal("creation receipt consumed capacity again")
	}
}

func newChat(kind, ref string, members []string) map[string]any {
	return map[string]any{"command_id": ref, "kind": kind, "agent_ids": members}
}

func localChatAgents(ctx context.Context, t *testing.T, client *mcp.ClientSession, labels ...string) []string {
	t.Helper()
	ids := make([]string, 0, len(labels))
	for _, label := range labels {
		agent := callLocalFactory(ctx, t, client, "work_agent_create", map[string]any{"command_id": "define-" + label, "name": "Agent " + label}, "")
		ids = append(ids, agent.ID)
	}
	return ids
}

func openLocalChatClient(ctx context.Context, t *testing.T, dir, chat, agent, file string, flags ...string) *mcp.ClientSession {
	t.Helper()
	path := filepath.Join(dir, file)
	args := []string{"chat-grant", "issue", "--chat", chat, "--owner", "owner", "--agent", agent, "--credential-file", path}
	requireAgentCLI(ctx, t, append(args, flags...)...)
	return connectScopedAgentTest(ctx, t, dir, path)
}

func chatMutation(ctx context.Context, t *testing.T, client *mcp.ClientSession, tool string, args map[string]any, code string) *localchatv1.Answer {
	t.Helper()
	var result struct {
		Answer workv1.Response `json:"answer"`
	}
	localCoordinationTool(ctx, t, client, tool, args, code != "", &result)
	if code != "" {
		if result.Answer.Error == nil || result.Answer.Error.Code != code || result.Answer.LocalChat != nil {
			t.Fatalf("%s got %v, want %s", tool, result.Answer.Error, code)
		}
		return nil
	}
	if result.Answer.LocalChat == nil || result.Answer.Error != nil {
		t.Fatalf("%s did not return a local Chat answer: %+v", tool, result.Answer)
	}
	return result.Answer.LocalChat
}

func localChatPost(ctx context.Context, t *testing.T, client *mcp.ClientSession, args map[string]any, code string) *localchatv1.Receipt {
	t.Helper()
	answer := chatMutation(ctx, t, client, "chat_agent_post", args, code)
	if code != "" {
		return nil
	}
	if answer.Posted == nil {
		t.Fatal("local Chat did not return the post receipt")
	}
	return answer.Posted
}

func localChatHistory(ctx context.Context, t *testing.T, client *mcp.ClientSession, after int64, limit int) *localchatv1.Page {
	t.Helper()
	var result workv1.Response
	localCoordinationTool(ctx, t, client, "chat_agent_inbox", map[string]any{"after_seq": after, "limit": limit}, false, &result)
	if result.LocalChat == nil || result.LocalChat.History == nil {
		t.Fatalf("local Chat inbox read failed: %+v", result)
	}
	return result.LocalChat.History
}

func assertLocalChatTools(ctx context.Context, t *testing.T, client *mcp.ClientSession) {
	t.Helper()
	list, err := client.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 2 || list.Tools[0].Name != "chat_agent_inbox" || list.Tools[1].Name != "chat_agent_post" {
		t.Fatalf("local Chat credential exposed non-chat tools: %+v %v", list, err)
	}
}

func assertChatActorCannotBeOverridden(ctx context.Context, t *testing.T, cfg config.WorkCoreConfig, file, chat, other string) {
	t.Helper()
	credential, err := readAgentCredential(file)
	if err != nil {
		t.Fatal(err)
	}
	p, err := json.Marshal(localchatv1.HistoryPayload{Secret: credential.Secret})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := clientOf(cfg).Do(ctx, workv1.Request{Op: localchatv1.OpHistory, ChatID: chat, Actor: other, Payload: p})
	if err != nil || reply.Error == nil || reply.Error.Code != workv1.CodeUnauthorized || reply.LocalChat != nil {
		t.Fatalf("a local Chat credential could read another actor's inbox: %+v %v", reply, err)
	}
}

func assertChatOwnerCannotBeOverridden(ctx context.Context, t *testing.T, cfg config.WorkCoreConfig, chat, member string) {
	t.Helper()
	p, err := json.Marshal(localchatv1.RevokePayload{AgentID: member})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := clientOf(cfg).Do(ctx, workv1.Request{Op: localchatv1.OpRevoke, ChatID: chat, Actor: "foreign-owner", Payload: p})
	if err != nil || reply.Error == nil || reply.Error.Code != workv1.CodeUnauthorized || reply.LocalChat != nil {
		t.Fatalf("foreign owner could revoke a local Chat credential: %+v %v", reply, err)
	}
}
