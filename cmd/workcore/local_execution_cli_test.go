package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestLocalWorkRunsTwoNativeAgentsThroughAcceptedResult(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	_, closeCore := openAgentPostTestCore(ctx, t, dir, cfg)
	const workID = "native-execution"
	registerLocalCoordinationFixture(ctx, t, dir, workID)
	localFixtureTask(ctx, t, workID, "root-task", "lead")
	leadFile := filepath.Join(dir, "lead-executor.json")
	workerFile := filepath.Join(dir, "worker-executor.json")
	requireAgentCLI(ctx, t, "agent-grant", "issue", "--work", workID, "--participant", "lead", "--recipients", "first",
		"--coordinate", "--execute-own-tasks", "--credential-file", leadFile)
	requireAgentCLI(ctx, t, "agent-grant", "issue", "--work", workID, "--participant", "first", "--recipients", "lead",
		"--execute-own-tasks", "--credential-file", workerFile)
	lead := connectScopedAgentTest(ctx, t, dir, leadFile)
	worker := connectScopedAgentTest(ctx, t, dir, workerFile)
	for i, goal := range []string{"Check the first fact.", "Check the second fact."} {
		parent := coordinationPage(ctx, t, lead).Items[0]
		localCoordinationCommand(ctx, t, lead, "work_agent_delegate", map[string]any{
			"command_id": goal, "parent_id": parent.ID, "expected_revision": parent.Revision,
			"target_id": "first", "goal": goal,
		}, "")
		if acts := localReadyItems(ctx, t, worker); len(acts) != i+1 {
			t.Fatalf("worker ready after delegation %d = %+v", i, acts)
		}
	}
	ready := localReadyItems(ctx, t, worker)
	if len(localReadyItems(ctx, t, lead)) != 0 {
		t.Fatal("the cooperator's task ran before its parts were complete")
	}
	firstArgs := claimLocalArgs("claim-first", ready[0])
	first := localExecutionCall(ctx, t, worker, "work_agent_claim", firstArgs, "").AgentClaim
	if first == nil || !first.Current || first.Goal != "Check the first fact." || first.ItemID != ready[0].ID {
		t.Fatalf("first native claim did not acquire the assigned task: %+v", first)
	}
	blockedArgs := claimLocalArgs("claim-at-cap", ready[1])
	if second := localExecutionCall(ctx, t, worker, "work_agent_claim", blockedArgs, "").AgentClaim; second == nil || second.Status != workv1.AgentClaimNotAcquired || !second.Retryable || second.ExecutionRequestID != "" {
		t.Fatalf("blocked claim should return a retryable miss with no attempt: %+v", second)
	}
	submit := map[string]any{"execution_request_id": first.ExecutionRequestID, "command_id": "submit-first", "text": "The first fact is confirmed.", "evidence": []string{"local-source-a"}}
	localExecutionCall(ctx, t, lead, "work_agent_submit", submit, "forbidden")

	closeCore()
	store, _ := openAgentPostTestCore(ctx, t, dir, cfg)
	replayed := localExecutionCall(ctx, t, worker, "work_agent_claim", firstArgs, "")
	if replayed.AgentClaim == nil || replayed.AgentClaim.ExecutionRequestID != first.ExecutionRequestID || !replayed.Receipt.Replayed {
		t.Fatalf("native client could not recover the claim after reopening: %+v", replayed)
	}
	localExecutionCall(ctx, t, worker, "work_agent_submit", submit, "")
	localFixtureAccept(ctx, t, workID, first.ItemID)
	if miss := localExecutionCall(ctx, t, worker, "work_agent_claim", blockedArgs, ""); miss.AgentClaim == nil || miss.AgentClaim.Status != workv1.AgentClaimNotAcquired || !miss.Receipt.Replayed {
		t.Fatalf("an exact replay changed the earlier capacity refusal: %+v", miss)
	}
	second := localExecutionCall(ctx, t, worker, "work_agent_claim", claimLocalArgs("claim-second", ready[1]), "").AgentClaim
	if second == nil || second.Goal != "Check the second fact." || !second.Current {
		t.Fatalf("parallel capacity did not return after completing the first result: %+v", second)
	}
	localExecutionCall(ctx, t, worker, "work_agent_end", map[string]any{
		"execution_request_id": second.ExecutionRequestID, "command_id": "second-retry", "outcome": "failed", "reason": "temporary native error",
	}, "")
	remaining := localReadyItems(ctx, t, worker)
	if len(remaining) != 1 || remaining[0].ID != second.ItemID {
		t.Fatalf("known failure did not make the second task ready within its attempt budget: %+v", remaining)
	}
	secondRetry := localExecutionCall(ctx, t, worker, "work_agent_claim", claimLocalArgs("retry-second", remaining[0]), "").AgentClaim
	if secondRetry == nil || secondRetry.ExecutionRequestID == second.ExecutionRequestID || secondRetry.Generation <= second.Generation {
		t.Fatalf("retry reused a previous execution claim: %+v", secondRetry)
	}
	localExecutionCall(ctx, t, worker, "work_agent_submit", map[string]any{
		"execution_request_id": secondRetry.ExecutionRequestID, "command_id": "submit-second", "text": "The second fact is confirmed.",
	}, "")
	localFixtureAccept(ctx, t, workID, second.ItemID)

	rootReady := localReadyItems(ctx, t, lead)
	if len(rootReady) != 1 || rootReady[0].ID != "root-task" {
		t.Fatalf("cooperator did not regain its task after acceptance of both parts: %+v", rootReady)
	}
	leadClaim := localExecutionCall(ctx, t, lead, "work_agent_claim", claimLocalArgs("claim-root", rootReady[0]), "").AgentClaim
	if leadClaim == nil || !leadClaim.Current {
		t.Fatalf("local cooperator could not take the resumed task: %+v", leadClaim)
	}
	localExecutionCall(ctx, t, lead, "work_agent_submit", map[string]any{
		"execution_request_id": leadClaim.ExecutionRequestID, "command_id": "submit-root", "text": "Both facts are confirmed.",
	}, "")
	localFixtureAccept(ctx, t, workID, "root-task")
	state, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	root, found := state.Item("root-task")
	if !found || root.State != work.ItemDone || len(state.Attempts) != 4 ||
		state.Attempts[0].Result == nil || state.Attempts[0].Result.SubmittedBy != "first" ||
		state.Attempts[3].Result == nil || state.Attempts[3].Result.SubmittedBy != "lead" {
		t.Fatalf("native Work did not persist its accepted results and agent identities: root=%+v attempts=%d", root, len(state.Attempts))
	}
	localFixtureTask(ctx, t, workID, "stop-local", "first")
	stopReady := localReadyItems(ctx, t, worker)
	if len(stopReady) != 1 {
		t.Fatalf("local stop task was not ready: %+v", stopReady)
	}
	stopArgs := claimLocalArgs("claim-stop", stopReady[0])
	running := localExecutionCall(ctx, t, worker, "work_agent_claim", stopArgs, "").AgentClaim
	if running == nil {
		t.Fatal("local stop task was not claimed")
	}
	requireAgentCLI(ctx, t, "command", "--work", workID, "--op", "stop", "--actor", "owner",
		"--command-id", "stop-native", "--payload", `{"item_id":"stop-local"}`)
	stopping := localExecutionCall(ctx, t, worker, "work_agent_claim", stopArgs, "").AgentClaim
	if stopping == nil || stopping.Current || stopping.State != string(work.ItemStopping) || stopping.Goal != "" || stopping.Context != "" {
		t.Fatalf("replayed local claim did not expose its stop status safely: %+v", stopping)
	}
	localExecutionCall(ctx, t, worker, "work_agent_end", map[string]any{
		"execution_request_id": running.ExecutionRequestID, "command_id": "confirm-stop", "outcome": "stopped",
	}, "")
	stopped := localExecutionCall(ctx, t, worker, "work_agent_claim", stopArgs, "").AgentClaim
	if stopped == nil || stopped.Current || stopped.State != string(work.ItemStopped) {
		t.Fatalf("local executor did not confirm the requested stop: %+v", stopped)
	}
	if pending, err := store.Pending(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("native execution leaked into the Core outbox: pending=%d err=%v", len(pending), err)
	}
}

func claimLocalArgs(id string, item workv1.AgentReadyItem) map[string]any {
	return map[string]any{"command_id": id, "item_id": item.ID, "expected_revision": item.Revision}
}

func localReadyItems(ctx context.Context, t *testing.T, session *mcp.ClientSession) []workv1.AgentReadyItem {
	t.Helper()
	var answer workv1.Response
	localCoordinationTool(ctx, t, session, "work_agent_ready", nil, false, &answer)
	if answer.AgentReady == nil {
		t.Fatalf("local ready page missing: %+v", answer)
	}
	return answer.AgentReady.Items
}

func localExecutionCall(ctx context.Context, t *testing.T, session *mcp.ClientSession, tool string, args map[string]any, wantCode string) workv1.Response {
	t.Helper()
	var result struct {
		Answer workv1.Response `json:"answer"`
	}
	localCoordinationTool(ctx, t, session, tool, args, wantCode != "", &result)
	if wantCode != "" {
		if result.Answer.Error == nil || result.Answer.Error.Code != wantCode {
			t.Fatalf("%s error %v, want %s", tool, result.Answer.Error, wantCode)
		}
		return result.Answer
	}
	if result.Answer.Receipt == nil || !result.Answer.Receipt.Applied {
		t.Fatalf("%s missing successful receipt: %+v", tool, result.Answer)
	}
	return result.Answer
}

func localFixtureAccept(ctx context.Context, t *testing.T, workID, itemID string) {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"item_id": itemID})
	if err != nil {
		t.Fatal(err)
	}
	requireAgentCLI(ctx, t, "command", "--work", workID, "--op", "accept_result", "--actor", "owner",
		"--command-id", "accept-"+itemID, "--payload", string(payload))
}
