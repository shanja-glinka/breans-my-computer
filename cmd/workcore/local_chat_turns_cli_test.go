package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localchatv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

func TestInstalledNativeChatWaitClaimAndCompleteOwnTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	_, closeCore := openAgentPostTestCore(ctx, t, dir, cfg)
	const source = "chat-turns-source"
	registerLocalCoordinationFixture(ctx, t, dir, source)
	factory := nativeTestMember(ctx, t, dir, source, "lead", "turns-factory.json", "--create-agents", "3", "--create-chats", "1")
	ids := localChatAgents(ctx, t, factory, "a", "b", "c")
	chat := chatMutation(ctx, t, factory, "work_agent_create_chat", newChat("group", "new-chat", ids), "").Created.ChatID
	a := openLocalChatClient(ctx, t, dir, chat, ids[0], "turns-a.json", "--recipients", ids[1]+","+ids[2], "--request-recipient", ids[1], "--read-history")
	b := openLocalChatClient(ctx, t, dir, chat, ids[1], "turns-b.json", "--recipients", ids[0], "--execute-own-turns", "--read-history")
	c := openLocalChatClient(ctx, t, dir, chat, ids[2], "turns-c.json", "--execute-own-turns")

	localChatPost(ctx, t, a, map[string]any{"command_id": "ordinary", "recipient_id": ids[1], "text": "A note does not create a turn."}, "")
	var timeout struct {
		Status    string `json:"status"`
		Retryable bool   `json:"retryable"`
	}
	localCoordinationTool(ctx, t, b, "chat_agent_wait_ready", map[string]any{"timeout_ms": 100}, false, &timeout)
	if timeout.Status != "timeout" || !timeout.Retryable {
		t.Fatalf("an ordinary note became a ready turn: %+v", timeout)
	}
	ready := waitNativeChatAsync(ctx, b)
	select {
	case early := <-ready:
		t.Fatalf("standby returned before addressed work: %+v", early)
	case <-time.After(100 * time.Millisecond):
	}
	request := func(ref, text string) string {
		t.Helper()
		return localChatPost(ctx, t, a, map[string]any{"command_id": ref, "recipient_id": ids[1], "request": true, "text": text}, "").TurnID
	}
	turn := request("request-1", "Check page eight.")
	wake := readNativeChatWait(t, <-ready)
	if len(wake) != 1 || wake[0].ID != turn || wake[0].Kind != "request" {
		t.Fatalf("wait did not return the exact ready request: %+v", wake)
	}
	claimArgs := map[string]any{"request_id": "claim-1", "turn_id": turn}
	chatMutation(ctx, t, c, "chat_agent_claim", claimArgs, workv1.CodeUnauthorized)
	claim := chatMutation(ctx, t, b, "chat_agent_claim", claimArgs, "").Claim
	if claim == nil || !claim.Active || claim.Goal != "Check page eight." || claim.LeaseUntilMS <= 0 {
		t.Fatalf("claim did not freeze the request goal: %+v", claim)
	}
	if turns := nativeChatReady(ctx, t, b); len(turns) != 0 {
		t.Fatalf("active lease remained claimable: %+v", turns)
	}
	chatMutation(ctx, t, b, "chat_agent_claim", map[string]any{"request_id": "duplicate-lease", "turn_id": turn}, localchatv1.CodeTurnUnavailable)
	closeCore()
	store, _ := openAgentPostTestCore(ctx, t, dir, cfg)
	replay := chatMutation(ctx, t, b, "chat_agent_claim", claimArgs, "").Claim
	if replay == nil || !replay.Replayed || !replay.Active || replay.LeaseID != claim.LeaseID || replay.LeaseUntilMS != claim.LeaseUntilMS {
		t.Fatalf("restart changed the active lease replay: %+v", replay)
	}
	completion := map[string]any{"request_id": "complete-1", "turn_id": turn, "lease_id": claim.LeaseID, "text": "Page eight confirms the claim."}
	chatMutation(ctx, t, c, "chat_agent_complete", completion, workv1.CodeUnauthorized)
	completed := chatMutation(ctx, t, b, "chat_agent_complete", completion, "").Completed
	if completed == nil || completed.TurnID != turn || completed.MessageSeq <= 0 {
		t.Fatalf("completion did not create an attributed reply: %+v", completed)
	}
	if old := chatMutation(ctx, t, b, "chat_agent_complete", completion, "").Completed; !old.Replayed || old.MessageSeq != completed.MessageSeq {
		t.Fatalf("completion replay changed its message: %+v", old)
	}
	completion["text"] = "Different reply under the same request ID."
	chatMutation(ctx, t, b, "chat_agent_complete", completion, workv1.CodeFingerprintMismatch)
	entries := localChatHistory(ctx, t, a, 0, 20).Messages
	if len(entries) != 3 || entries[2].SenderID != ids[1] || entries[2].Seq != completed.MessageSeq || entries[2].Text != "Page eight confirms the claim." {
		t.Fatalf("request origin did not receive exactly one attributed reply: %+v", entries)
	}
	if old := chatMutation(ctx, t, b, "chat_agent_claim", claimArgs, "").Claim; !old.Replayed || old.Active || old.Goal != "" {
		t.Fatalf("finished lease replay exposed an old prompt: %+v", old)
	}

	quietID := request("request-2", "This may end quietly.")
	q := chatMutation(ctx, t, b, "chat_agent_claim", map[string]any{"request_id": "claim-2", "turn_id": quietID}, "").Claim
	quiet := chatMutation(ctx, t, b, "chat_agent_complete", map[string]any{"request_id": "quiet", "turn_id": quietID, "lease_id": q.LeaseID}, "").Completed
	if quiet == nil || quiet.MessageSeq != 0 || len(localChatHistory(ctx, t, a, 0, 20).Messages) != 4 {
		t.Fatalf("quiet completion emitted a new message: %+v", quiet)
	}
	third := request("request-3", "This claim will be revoked.")
	r := chatMutation(ctx, t, b, "chat_agent_claim", map[string]any{"request_id": "claim-3", "turn_id": third}, "").Claim
	oldReady := request("request-4", "A pre-grant private request must be hidden.")
	requireAgentCLI(ctx, t, "chat-grant", "revoke", "--chat", chat, "--owner", "owner", "--agent", ids[1])
	chatMutation(ctx, t, b, "chat_agent_complete", map[string]any{"request_id": "revoked-completion", "turn_id": third, "lease_id": r.LeaseID, "text": "Do not save."}, workv1.CodeUnauthorized)
	rotated := openLocalChatClient(ctx, t, dir, chat, ids[1], "turns-b-reissued.json", "--recipients", ids[0], "--execute-own-turns", "--read-history")
	if got := nativeChatReady(ctx, t, rotated); len(got) != 0 {
		t.Fatalf("a new credential could see pre-grant turns: %+v", got)
	}
	chatMutation(ctx, t, rotated, "chat_agent_claim", map[string]any{"request_id": "pre-grant-claim", "turn_id": oldReady}, workv1.CodeUnauthorized)
	completion["text"] = "Page eight confirms the claim."
	chatMutation(ctx, t, rotated, "chat_agent_complete", completion, workv1.CodeUnauthorized)
	fresh := request("request-5", "This request belongs to the new credential.")
	got := nativeChatReady(ctx, t, rotated)
	if len(got) != 1 || got[0].ID != fresh {
		t.Fatalf("reissued grant did not receive only its newly authorized request: %+v", got)
	}
	if pending, err := store.Pending(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("local Chat execution leaked into the Work outbox: %d %v", len(pending), err)
	}
}

func nativeChatReady(ctx context.Context, t *testing.T, client *mcp.ClientSession) []localchatv1.ReadyTurn {
	t.Helper()
	var out workv1.Response
	localCoordinationTool(ctx, t, client, "chat_agent_ready", nil, false, &out)
	if out.LocalChat == nil || out.LocalChat.Ready == nil {
		t.Fatalf("ready Chat turns not returned: %+v", out)
	}
	return *out.LocalChat.Ready
}

type nativeChatWaitResult struct {
	result *mcp.CallToolResult
	err    error
}

func waitNativeChatAsync(ctx context.Context, client *mcp.ClientSession) <-chan nativeChatWaitResult {
	out := make(chan nativeChatWaitResult, 1)
	go func() {
		r, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "chat_agent_wait_ready", Arguments: map[string]any{"timeout_ms": 3000}})
		out <- nativeChatWaitResult{result: r, err: err}
	}()
	return out
}

func readNativeChatWait(t *testing.T, in nativeChatWaitResult) []localchatv1.ReadyTurn {
	t.Helper()
	if in.err != nil || in.result == nil || in.result.IsError || len(in.result.Content) != 1 {
		t.Fatalf("native Chat wait failed: %+v %v", in.result, in.err)
	}
	var out workv1.Response
	if text, ok := in.result.Content[0].(*mcp.TextContent); !ok || json.Unmarshal([]byte(text.Text), &out) != nil || out.LocalChat == nil || out.LocalChat.Ready == nil {
		t.Fatalf("native Chat wait did not return a ready page: %+v", in.result)
	}
	return *out.LocalChat.Ready
}
