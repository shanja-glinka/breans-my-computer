package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Two deterministic MCP clients run in separate processes. The test owner
// gives each one its own task, but never forwards either client's messages.
func TestExternalWorkPeersReturnAnAnswerAndRespectRevocation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if role := os.Getenv("BREANS_TEST_SCOPED_PEER"); role != "" {
		runScopedPeer(ctx, t, role)
		return
	}
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	store, _ := openAgentPostTestCore(ctx, t, dir, cfg)
	const workID = "external-peers"
	registerLocalCoordinationFixture(ctx, t, dir, workID)
	const question = "Which phone number belongs on the price page?"
	answer := "Example extension " + filepath.Base(dir)
	var clients []*exec.Cmd
	for _, task := range []struct{ actor, peer, goal string }{{"first", "lead", question}, {"lead", "first", answer}} {
		payload, err := json.Marshal(map[string]string{
			"item_id": "ask-" + task.actor, "message_id": "source-" + task.actor, "addressed_to": task.actor, "text": task.goal,
		})
		if err != nil {
			t.Fatal(err)
		}
		requireAgentCLI(ctx, t, "command", "--work", workID, "--actor", "owner", "--op", "accept_message",
			"--command-id", "assign-"+task.actor, "--payload", string(payload))
		requireAgentCLI(ctx, t, "agent-grant", "issue", "--work", workID, "--participant", task.actor, "--recipients", task.peer,
			"--read-inbox", "--execute-own-tasks", "--credential-file", filepath.Join(dir, task.actor+".json"))
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestExternalWorkPeersReturnAnAnswerAndRespectRevocation$")
		cmd.Env = []string{"WORKCORE_DATA_DIR=" + dir, "BREANS_TEST_SCOPED_PEER=" + task.actor}
		cmd.Stdout = &bytes.Buffer{}
		cmd.Stderr = cmd.Stdout
		clients = append(clients, cmd)
	}
	for _, cmd := range clients {
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
	}
	for _, cmd := range clients {
		if err := cmd.Wait(); err != nil {
			cancel()
			t.Errorf("external client: %v\n%s", err, cmd.Stdout)
		}
	}
	if t.Failed() {
		return
	}
	localFixtureAccept(ctx, t, workID, "ask-first")
	localFixtureAccept(ctx, t, workID, "ask-lead")
	state, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, attempt := range state.Attempts {
		result := attempt.Result
		if result == nil {
			t.Fatal("an external client did not submit its answer")
		}
		item, found := state.Item(result.ItemID)
		if !found || item.State != work.ItemDone || result.ItemID != "ask-"+result.SubmittedBy {
			t.Fatalf("unaccepted or misattributed answer from %s", result.SubmittedBy)
		}
		got[result.SubmittedBy] = result.Text
	}
	if len(state.Attempts) != 2 || got["first"] != answer || got["lead"] != question {
		t.Fatalf("the clients did not exchange their separate task contents: %v", got)
	}

	localFixtureTask(ctx, t, workID, "withdrawn", "first")
	first := connectScopedAgentTest(ctx, t, dir, filepath.Join(dir, "first.json"))
	claim := claimScopedPeerTask(ctx, t, first)
	requireAgentCLI(ctx, t, "agent-grant", "revoke", "--work", workID, "--participant", "first")
	readScopedAgentInbox(ctx, t, first, 0, 10, workv1.CodeUnauthorized)
	localExecutionCall(ctx, t, first, "work_agent_submit", map[string]any{
		"execution_request_id": claim.ExecutionRequestID, "command_id": "too-late", "text": "After revocation",
	}, workv1.CodeUnauthorized)
	after, err := store.Load(ctx, workID)
	if err != nil || len(after.Attempts) != 3 || after.Attempts[2].Result != nil {
		t.Fatalf("revoked client changed the stored outcome: %v", err)
	}
	if pending, err := store.Pending(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("local exchange reached the site outbox: pending=%d err=%v", len(pending), err)
	}
}

func runScopedPeer(ctx context.Context, t *testing.T, role string) {
	t.Helper()
	dir := os.Getenv("WORKCORE_DATA_DIR")
	if dir == "" || (role != "first" && role != "lead") {
		t.Fatal("missing test peer configuration")
	}
	client := connectScopedAgentTest(ctx, t, dir, filepath.Join(dir, role+".json"))
	claim := claimScopedPeerTask(ctx, t, client)
	post := func(to string) {
		localExecutionCall(ctx, t, client, "work_agent_post", map[string]any{
			"command_id": "note-" + role, "recipient_id": to, "text": claim.Goal,
		}, "")
	}
	peer := "first"
	if role == "first" {
		peer = "lead"
		post(peer)
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		page := readScopedAgentInbox(ctx, t, client, 0, 2, "")
		if len(page.Messages) != 0 {
			if len(page.Messages) != 1 || page.Messages[0].From != peer {
				t.Fatalf("unexpected messages for %s", role)
			}
			if role == "lead" {
				post(peer)
			}
			localExecutionCall(ctx, t, client, "work_agent_submit", map[string]any{
				"execution_request_id": claim.ExecutionRequestID, "command_id": "submit-" + role, "text": page.Messages[0].Text,
			}, "")
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
}

func claimScopedPeerTask(ctx context.Context, t *testing.T, client *mcp.ClientSession) *workv1.AgentClaim {
	t.Helper()
	items := localReadyItems(ctx, t, client)
	if len(items) != 1 {
		t.Fatalf("expected one addressable task, got %d", len(items))
	}
	args := claimLocalArgs("claim-"+items[0].ID, items[0])
	claim := localExecutionCall(ctx, t, client, "work_agent_claim", args, "").AgentClaim
	if claim == nil || !claim.Current || claim.Goal == "" {
		t.Fatal("external client could not claim its own task")
	}
	return claim
}
