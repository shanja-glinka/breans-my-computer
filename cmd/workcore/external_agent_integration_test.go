package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

func TestWorkcoreStdioProcess(_ *testing.T) {
	if os.Getenv("BREANS_TEST_WORKCORE_STDIO") == "1" {
		os.Exit(run(context.Background(), []string{"mcp"}, os.Stdout, os.Stderr))
	}
}

func TestProviderNeutralClientRegistersWorkAndReadsItsReply(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "workcore-client-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("WORKCORE_DATA_DIR", dir)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	store, err := worksqlite.Open(ctx, dir, clock.NewSystem())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server, err := workapi.Listen(ctx, cfg.SocketPath(), socketDeps(store, nil, nil, cfg, workruntime.NewNotes()), cfg.RequestTimeout)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-served; err != nil {
			t.Errorf("owner socket: %v", err)
		}
	})
	// The separate process uses the same standard stdio MCP entry point as the installed binary.
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkcoreStdioProcess$")
	command.Env = []string{"BREANS_TEST_WORKCORE_STDIO=1", "WORKCORE_DATA_DIR=" + dir}
	c, err := mcp.NewClient(&mcp.Implementation{Name: "external-fixture", Version: "1"}, nil).
		Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	call := func(name string, args map[string]any) []byte {
		t.Helper()
		result, err := c.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError || len(result.Content) != 1 {
			t.Fatalf("%s: %+v, %v", name, result, err)
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatalf("%s returned %T", name, result.Content[0])
		}
		return []byte(text.Text)
	}
	const wid = "external-test-work"
	call("work_register", map[string]any{
		"work_id": wid, "command_id": "register", "owner_id": "owner", "config_revision": "external-test-v1",
		"participants":      []map[string]string{{"id": "assistant", "agent_id": "fixture-agent"}},
		"representative_id": "assistant", "max_parallel_per_participant": 1, "max_attempts": 2,
	})
	recorder := workruntime.NewRecordResult(store)
	delivery := workruntime.NewDeliver(store, store, acceptingRegistrar{}, &unreachableExecutor{}, recorder)
	if _, err := delivery.Execute(ctx); err != nil {
		t.Fatalf("confirm fixture registration: %v", err)
	}
	call("work_command", map[string]any{
		"work_id": wid, "command_id": "send", "actor": "owner", "op": "accept_message",
		"payload": map[string]string{
			"item_id": "request", "message_id": "first-message", "text": "Reply to this request privately.", "addressed_to": "assistant",
		},
	})
	scheduled, err := testSchedule(store).Execute(ctx, workruntime.ScheduleRequest{WorkID: wid, Origin: threadcore.OriginSystem})
	if err != nil || len(scheduled.State.Attempts) != 1 {
		t.Fatalf("schedule fixture attempt: %v, %d attempts", err, len(scheduled.State.Attempts))
	}
	id := scheduled.State.Attempts[0].ExecutionRequestID
	wait := func(timeout int) []byte {
		t.Helper()
		return call("work_wait_result", map[string]any{"work_id": wid, "execution_request_id": id, "timeout_ms": timeout})
	}
	var timeout struct {
		Status    string `json:"status"`
		Retryable bool   `json:"retryable"`
	}
	if err := json.Unmarshal(wait(50), &timeout); err != nil || timeout.Status != "timeout" || !timeout.Retryable {
		t.Fatalf("no result yet must be a retryable timeout: %+v, %v", timeout, err)
	}
	const reply = "The result is available for this caller to read."
	recorded, err := recorder.Execute(ctx, workruntime.ResultRequest{WorkID: wid, Report: workstate.ExecutionReport{
		ExecutionRequestID: id, Status: workstate.ExecutionSucceeded, Result: reply,
	}})
	if err != nil || !recorded.Recorded {
		t.Fatalf("record the synthetic result: %v", err)
	}
	var response workv1.Response
	if err := json.Unmarshal(wait(1000), &response); err != nil || response.Result == nil ||
		response.Result.ExecutionRequestID != id || response.Result.Text != reply {
		t.Fatalf("external result: %+v, %v", response, err)
	}
}
