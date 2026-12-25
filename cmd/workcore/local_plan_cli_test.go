package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

func TestLocalAgentCanScheduleAndClaimAfterStandaloneCoreRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	closeCore := startStandalonePlanCore(ctx, t, cfg)
	const workID = "planner-alone"
	registerLocalCoordinationFixture(ctx, t, dir, workID)
	credential := filepath.Join(dir, "planner.credential.json")
	requireAgentCLI(ctx, t, "agent-grant", "issue", "--work", workID, "--participant", "first",
		"--recipients", "lead", "--schedule-own", "--execute-own-tasks", "--credential-file", credential)
	agent := connectScopedAgentTest(ctx, t, dir, credential)
	create := map[string]any{
		"action": "create", "plan_id": "after-boot", "command_id": "after-boot",
		"kind": "once", "text": "Check the test condition.",
		"run_at": time.Now().Add(2 * time.Second).UTC().Truncate(time.Millisecond).Format(time.RFC3339Nano),
	}
	if started := localPlanCall(ctx, t, agent, create, "").Plans[0]; started.Status != "active" || started.Version != 1 {
		t.Fatalf("plan was not accepted: %+v", started)
	}
	closeCore()
	_ = startStandalonePlanCore(ctx, t, cfg)
	if answer := localPlanCall(ctx, t, agent, create, ""); !answer.Replayed || answer.CommandID != "after-boot" {
		t.Fatalf("exact create was not replayed after standalone restart: %+v", answer)
	}
	create["text"] = "A changed action must not reuse this id."
	localPlanCall(ctx, t, agent, create, workv1.CodeFingerprintMismatch)

	ready := waitForPlannedTask(ctx, t, agent)
	got := localPlanCall(ctx, t, agent, map[string]any{"action": "get", "plan_id": "after-boot"}, "").Plans[0]
	if got.Status != "done" || got.RunCount != 1 || got.LastItemID != ready.ID {
		t.Fatalf("materialized plan: %+v, ready task: %+v", got, ready)
	}
	claim := localExecutionCall(ctx, t, agent, "work_agent_claim", claimLocalArgs("claim-planned", ready), "").AgentClaim
	if claim == nil || !claim.Current || claim.Goal != "Check the test condition." {
		t.Fatalf("native runtime could not claim the planned task: %+v", claim)
	}
	localExecutionCall(ctx, t, agent, "work_agent_submit", map[string]any{
		"command_id": "planned-result", "execution_request_id": claim.ExecutionRequestID, "text": "Condition checked.",
	}, "")
	localFixtureAccept(ctx, t, workID, ready.ID)
	resp, err := clientOf(cfg).Do(ctx, workv1.Request{Op: workv1.OpMessages, WorkID: workID})
	if err != nil || resp.Messages == nil || len(resp.Messages.Messages) != 1 ||
		resp.Messages.Messages[0].AuthorID != workruntime.DutyAuthorID || resp.Messages.Messages[0].AddressedTo != "first" {
		t.Fatalf("expected one system-origin message for the planning agent: %+v, %v", resp.Messages, err)
	}

	localPlanCall(ctx, t, agent, map[string]any{
		"action": "create", "plan_id": "check-event", "command_id": "create-event",
		"kind": "event", "text": "Collect a test event.", "event_key": "test.data-ready",
	}, "")
	localPlanCall(ctx, t, agent, map[string]any{
		"action": "pause", "plan_id": "check-event", "command_id": "pause-event", "expected_version": 1,
	}, "")
	requireAgentCLI(ctx, t, "agent-plan-event", "--work", workID, "--key", "test.data-ready", "--event-id", "lost-while-paused")
	localPlanCall(ctx, t, agent, map[string]any{
		"action": "resume", "plan_id": "check-event", "command_id": "resume-event", "expected_version": 2,
	}, "")
	requireAgentCLI(ctx, t, "agent-plan-event", "--work", workID, "--key", "test.data-ready", "--event-id", "lost-while-paused")
	if listed := localPlanCall(ctx, t, agent, map[string]any{"action": "list"}, "").Plans; len(listed) != 1 || listed[0].NextAt != "" {
		t.Fatalf("an old/replayed event armed the resumed plan: %+v", listed)
	}
	requireAgentCLI(ctx, t, "agent-plan-event", "--work", workID, "--key", "test.data-ready", "--event-id", "ready-v1")
	eventTask := waitForPlannedTask(ctx, t, agent)
	if eventTask.ID == ready.ID {
		t.Fatal("event reused the earlier one-shot task")
	}
	requireAgentCLI(ctx, t, "agent-grant", "revoke", "--work", workID, "--participant", "first")
	localPlanCall(ctx, t, agent, map[string]any{"action": "list"}, workv1.CodeUnauthorized)
}

func startStandalonePlanCore(ctx context.Context, t *testing.T, cfg config.WorkCoreConfig) func() {
	t.Helper()
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		var diag strings.Builder
		if code := run(cctx, []string{"serve", "--executor=none"}, io.Discard, &diag); code != exitOK {
			done <- fmt.Errorf("standalone workcore exited %d: %s", code, diag.String())
			return
		}
		done <- nil
	}()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if resp, err := clientOf(cfg).Do(ctx, workv1.Request{Op: workv1.OpWorks}); err == nil && resp.Error == nil {
			break
		}
		select {
		case err := <-done:
			cancel()
			t.Fatalf("standalone core exited before listening: %v", err)
		case <-ctx.Done():
			cancel()
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
	}
	stopped := false
	closeCore := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(closeCore)
	return closeCore
}

func localPlanCall(ctx context.Context, t *testing.T, agent *mcp.ClientSession, args map[string]any, errorCode string) *workv1.LocalPlanResult {
	t.Helper()
	var response workv1.Response
	localCoordinationTool(ctx, t, agent, "work_agent_plan", args, errorCode != "", &response)
	if errorCode != "" {
		if response.Error == nil || response.Error.Code != errorCode {
			t.Fatalf("unexpected local plan failure: %+v", response.Error)
		}
		return nil
	}
	if response.LocalPlans == nil {
		t.Fatal("no local plan result")
	}
	return response.LocalPlans
}

func waitForPlannedTask(ctx context.Context, t *testing.T, agent *mcp.ClientSession) workv1.AgentReadyItem {
	t.Helper()
	tick := time.NewTicker(30 * time.Millisecond)
	defer tick.Stop()
	for {
		if items := localReadyItems(ctx, t, agent); len(items) == 1 {
			return items[0]
		} else if len(items) > 1 {
			t.Fatalf("one deadline created multiple ready tasks: %+v", items)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
	}
}
