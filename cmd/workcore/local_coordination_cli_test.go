package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

func TestExplicitLocalCooperatorDelegatesAndReassignsThroughMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	store, closeCore := openAgentPostTestCore(ctx, t, dir, cfg)
	const workID = "local-coordination"
	registerLocalCoordinationFixture(ctx, t, dir, workID)
	state, err := store.Load(ctx, workID)
	if err != nil || !state.Work.LocalOnly || state.Cooperator() != "lead" || state.Work.RepresentativeID != "rep" {
		t.Fatalf("local Work roles lost: cooperator %q representative %q local %t, %v", state.Cooperator(), state.Work.RepresentativeID, state.Work.LocalOnly, err)
	}
	if pending, err := store.Pending(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("local Work queued for Core: %d, %v", len(pending), err)
	}
	if _, err := workruntime.NewPushEvents(store, store, nil, nil).Execute(ctx, workID); err != nil {
		t.Fatalf("local Work tried to push: %v", err)
	}

	localFixtureTask(ctx, t, workID, "owned", "lead")
	localFixtureTask(ctx, t, workID, "another", "first")
	cred := filepath.Join(dir, "lead.json")
	requireAgentCLI(ctx, t, "agent-grant", "issue", "--work", workID, "--participant", "lead", "--recipients", "first,second", "--coordinate", "--credential-file", cred)
	scope := connectScopedAgentTest(ctx, t, dir, cred)

	page := coordinationPage(ctx, t, scope)
	if len(page.Items) != 1 || page.Items[0].ID != "owned" || !page.Items[0].Delegate || page.Items[0].Assign {
		t.Fatalf("local coordination visibility is wrong: %+v", page)
	}
	delegation := map[string]any{
		"command_id": "part", "parent_id": "owned", "expected_revision": page.Items[0].Revision,
		"target_id": "first", "goal": "Check the evidence.",
	}
	localCoordinationCommand(ctx, t, scope, "work_agent_delegate", delegation, "")
	page = coordinationPage(ctx, t, scope)
	if len(page.Items) != 2 || page.Items[1].ParentID != "owned" || !page.Items[1].Assign || page.Items[1].Goal != "Check the evidence." {
		t.Fatalf("delegated part was not visible and assignable: %+v", page)
	}
	part := page.Items[1]
	assign := map[string]any{"command_id": "assign", "item_id": part.ID, "expected_revision": part.Revision, "assignee_id": "second"}
	localCoordinationCommand(ctx, t, scope, "work_agent_assign", assign, "")
	localCoordinationCommand(ctx, t, scope, "work_agent_assign", map[string]any{
		"command_id": "take-other", "item_id": "another", "expected_revision": 2, "assignee_id": "second",
	}, "forbidden")
	localCoordinationCommand(ctx, t, scope, "work_agent_assign", map[string]any{
		"command_id": "stale", "item_id": part.ID, "expected_revision": part.Revision, "assignee_id": "first",
	}, "stale_revision")

	ordinary := filepath.Join(dir, "ordinary.json")
	requireAgentCLI(ctx, t, "agent-grant", "issue", "--work", workID, "--participant", "first", "--recipients", "lead", "--credential-file", ordinary)
	ordinaryScope := connectScopedAgentTest(ctx, t, dir, ordinary)
	list, err := ordinaryScope.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 2 {
		t.Fatalf("ordinary agent received coordination tools: %+v, %v", list, err)
	}
	rawCredential, err := readAgentCredential(ordinary)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(workv1.AgentAssignPayload{
		Secret: rawCredential.Secret, ItemID: part.ID, ExpectedRevision: part.Revision + 1, AssigneeID: "first",
	})
	if err != nil {
		t.Fatal(err)
	}
	response, err := clientOf(cfg).Do(ctx, workv1.Request{
		Op: workv1.OpAgentAssign, WorkID: workID, Actor: "first", CommandID: "pretend", Payload: payload,
	})
	if err != nil || response.Error == nil || response.Error.Code != workv1.CodeUnauthorized {
		t.Fatalf("ordinary authenticated agent escaped its grant: %+v, %v", response.Error, err)
	}

	closeCore()
	store, _ = openAgentPostTestCore(ctx, t, dir, cfg)
	if rep := localCoordinationCommand(ctx, t, scope, "work_agent_assign", assign, ""); !rep.Replayed {
		t.Fatalf("assign did not replay after reopening: %+v", rep)
	}
	state, err = store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	child, ok := state.Item(part.ID)
	if !ok || child.AuthorID != "lead" || child.AssigneeID != "second" || child.Role != "worker" || child.ParentID != "owned" || len(state.Attempts) != 0 {
		t.Fatalf("delegated assignment changed unrelated Work semantics: %+v, attempts %d", child, len(state.Attempts))
	}
	requireAgentCLI(ctx, t, "agent-grant", "revoke", "--work", workID, "--participant", "lead")
	localCoordinationCommand(ctx, t, scope, "work_agent_assign", assign, workv1.CodeUnauthorized)
}

func agentTestDataDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ag-coord-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("WORKCORE_DATA_DIR", dir)
	return dir
}

func registerLocalCoordinationFixture(ctx context.Context, t *testing.T, dir, workID string) {
	t.Helper()
	var members []workv1.Participant
	for _, id := range []string{"rep", "lead", "first", "second"} {
		members = append(members, workv1.Participant{ID: id, AgentID: "agent-" + id, Roles: []string{"worker"}, DefaultRole: "worker"})
	}
	registerLocalFixture(ctx, t, dir, workv1.WorkConfig{
		ID: workID, OwnerID: "owner", RepresentativeID: "rep", LocalCooperatorID: "lead", ConfigRevision: "v1",
		Participants: members, Limits: workv1.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 2},
	})
}

func registerLocalFixture(ctx context.Context, t *testing.T, dir string, cfg workv1.WorkConfig) {
	t.Helper()
	workJSON, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "local-work.json")
	if err := os.WriteFile(path, workJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	requireAgentCLI(ctx, t, "register", "--file", path, "--command-id", "register")
}

func localFixtureTask(ctx context.Context, t *testing.T, workID, itemID, to string) {
	t.Helper()
	payload, err := json.Marshal(map[string]string{
		"item_id": itemID, "message_id": itemID + "-source", "text": "Owner's assignment " + itemID, "addressed_to": to,
	})
	if err != nil {
		t.Fatal(err)
	}
	requireAgentCLI(ctx, t, "command", "--work", workID, "--actor", "owner", "--op", "accept_message",
		"--command-id", itemID+"-accept", "--payload", string(payload))
}

func requireAgentCLI(ctx context.Context, t *testing.T, args ...string) {
	t.Helper()
	var stdout, stderr strings.Builder
	if code := run(ctx, args, &stdout, &stderr); code != exitOK {
		t.Fatalf("owner %v: exit %d %s %s", args, code, stdout.String(), stderr.String())
	}
}

func coordinationPage(ctx context.Context, t *testing.T, session *mcp.ClientSession) *workv1.AgentCoordinationPage {
	t.Helper()
	var answer workv1.Response
	localCoordinationTool(ctx, t, session, "work_agent_coordination", nil, false, &answer)
	if answer.AgentCoordination == nil {
		t.Fatalf("coordination page missing: %+v", answer)
	}
	return answer.AgentCoordination
}

func localCoordinationCommand(ctx context.Context, t *testing.T, session *mcp.ClientSession, tool string, args map[string]any, wantCode string) *workv1.Receipt {
	t.Helper()
	var result struct {
		Answer workv1.Response `json:"answer"`
	}
	localCoordinationTool(ctx, t, session, tool, args, wantCode != "", &result)
	if wantCode != "" {
		if result.Answer.Error == nil || result.Answer.Error.Code != wantCode {
			t.Fatalf("%s error %v, want %s", tool, result.Answer.Error, wantCode)
		}
		return result.Answer.Receipt
	}
	if result.Answer.Receipt == nil || !result.Answer.Receipt.Applied {
		t.Fatalf("%s missing successful receipt: %+v", tool, result.Answer)
	}
	return result.Answer.Receipt
}

func localCoordinationTool(ctx context.Context, t *testing.T, session *mcp.ClientSession, tool string, args map[string]any, wantError bool, out any) {
	t.Helper()
	answer, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil || answer.IsError != wantError || len(answer.Content) != 1 {
		t.Fatalf("%s: %+v, %v", tool, answer, err)
	}
	body, ok := answer.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("%s returned no JSON", tool)
	}
	if err := json.Unmarshal([]byte(body.Text), out); err != nil {
		t.Fatal(err)
	}
}
