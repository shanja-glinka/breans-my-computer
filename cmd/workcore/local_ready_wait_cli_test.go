package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

func TestNativeStandbyWaitWakesOnlyForItsOwnReadyWork(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	store, _ := openAgentPostTestCore(ctx, t, dir, cfg)
	const id = "native-standby"
	registerLocalCoordinationFixture(ctx, t, dir, id)
	receiver := nativeTestMember(ctx, t, dir, id, "first", "ready.json", "--execute-own-tasks")
	sender := nativeTestMember(ctx, t, dir, id, "lead", "sender.json", "--recipients", "first", "--wake-recipient", "first")
	type readyCall struct {
		result *mcp.CallToolResult
		err    error
	}
	wait := func(timeout int) readyCall {
		result, err := receiver.CallTool(ctx, &mcp.CallToolParams{Name: "work_agent_wait_ready", Arguments: map[string]any{"timeout_ms": timeout}})
		return readyCall{result, err}
	}
	parse := func(call readyCall, wantError bool, value any) {
		t.Helper()
		if call.err != nil || call.result == nil || call.result.IsError != wantError || len(call.result.Content) != 1 {
			t.Fatalf("standby response failed: %+v %v", call.result, call.err)
		}
		text, ok := call.result.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatal("standby response did not contain text")
		}
		if err := json.Unmarshal([]byte(text.Text), value); err != nil {
			t.Fatal(err)
		}
	}
	localFixtureTask(ctx, t, id, "other-agent-task", "second")
	localExecutionCall(ctx, t, sender, "work_agent_post", map[string]any{
		"command_id": "ordinary-note", "recipient_id": "first", "text": "A note does not start a turn.",
	}, "")
	var timeout struct {
		Status    string `json:"status"`
		Retryable bool   `json:"retryable"`
	}
	parse(wait(150), false, &timeout)
	if timeout.Status != "timeout" || !timeout.Retryable {
		t.Fatalf("another member's task or ordinary note woke the recipient: %+v", timeout)
	}

	waiting := make(chan readyCall, 1)
	go func() { waiting <- wait(3000) }()
	select {
	case call := <-waiting:
		t.Fatalf("standby returned before any task was ready for it: %+v", call.result)
	case <-time.After(100 * time.Millisecond):
	}
	localExecutionCall(ctx, t, sender, "work_agent_post", map[string]any{
		"command_id": "direct-request", "recipient_id": "first", "request": true, "text": "Please check the team note.",
	}, "")
	var answer workv1.Response
	parse(<-waiting, false, &answer)
	if answer.AgentReady == nil || len(answer.AgentReady.Items) != 1 || answer.AgentReady.Items[0].ID == "other-agent-task" {
		t.Fatalf("the wait did not return this agent's new inbox task: %+v", answer.AgentReady)
	}
	state, err := store.Load(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Attempts) != 0 {
		t.Fatal("waiting itself claimed a task")
	}
	localExecutionCall(ctx, t, receiver, "work_agent_claim", claimLocalArgs("after-wake", answer.AgentReady.Items[0]), "")
	go func() { waiting <- wait(3000) }()
	requireAgentCLI(ctx, t, "agent-grant", "revoke", "--work", id, "--participant", "first")
	var denied workv1.Response
	parse(<-waiting, true, &denied)
	if denied.Error == nil || denied.Error.Code != workv1.CodeUnauthorized || denied.AgentReady != nil {
		t.Fatalf("standby granted access after revocation: %+v", denied)
	}
}
