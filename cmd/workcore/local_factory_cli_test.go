package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestLocalFactoryThroughScopedMCPUsesDurableAtomicBudgets(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	store, closeCore := openAgentPostTestCore(ctx, t, dir, cfg)
	const sourceWork = "factory-source"
	registerLocalCoordinationFixture(ctx, t, dir, sourceWork)
	issueFactory := func(fileName string) *mcp.ClientSession {
		t.Helper()
		file := filepath.Join(dir, fileName)
		requireAgentCLI(ctx, t, "agent-grant", "issue", "--work", sourceWork, "--participant", "lead", "--recipients", "first",
			"--create-agents", "2", "--create-works", "2", "--credential-file", file)
		return connectScopedAgentTest(ctx, t, dir, file)
	}
	session := issueFactory("factory-old.json")
	firstArgs := map[string]any{"command_id": "agent-1", "name": "Local reader", "instructions": "Read notes for this Work."}
	first := callLocalFactory(ctx, t, session, "work_agent_create", firstArgs, "")
	if replay := callLocalFactory(ctx, t, session, "work_agent_create", firstArgs, ""); replay.ID != first.ID || !replay.Replayed {
		t.Fatalf("local agent replay changed its identity: %+v %+v", first, replay)
	}
	callLocalFactory(ctx, t, session, "work_agent_create", map[string]any{"command_id": "agent-1", "name": "Changed"}, workv1.CodeFingerprintMismatch)

	second := raceLocalFactoryBudget(ctx, t, session)
	callLocalFactory(ctx, t, session, "work_agent_create_work", map[string]any{
		"command_id": "foreign", "agent_ids": []string{"agent-first"}, "representative_agent_id": "agent-first",
	}, workv1.CodeUnauthorized)
	team := []string{first.ID, second.ID}
	firstWorkArgs := map[string]any{"command_id": "work-1", "agent_ids": team, "representative_agent_id": first.ID}
	firstWork := callLocalFactory(ctx, t, session, "work_agent_create_work", firstWorkArgs, "")
	secondWork := callLocalFactory(ctx, t, session, "work_agent_create_work", map[string]any{
		"command_id": "work-2", "agent_ids": team, "representative_agent_id": second.ID,
	}, "")
	if firstWork.ID == secondWork.ID {
		t.Fatalf("independent local Works share an identity: %+v %+v", firstWork, secondWork)
	}
	overWork := map[string]any{"command_id": "work-over", "agent_ids": team, "representative_agent_id": first.ID}
	callLocalFactory(ctx, t, session, "work_agent_create_work", overWork, workv1.CodeFactoryLimit)
	assertFactoryRows(ctx, t, dir, store, firstWork.ID, secondWork.ID)

	closeCore()
	store, _ = openAgentPostTestCore(ctx, t, dir, cfg)
	factorySource, err := store.Load(ctx, sourceWork)
	if err != nil {
		t.Fatal(err)
	}
	reconfigured := factorySource.Work
	reconfigured.ConfigRevision = "v2"
	if receipt, _, err := store.Apply(ctx, sourceWork, "new-source-revision", "new-source-revision", func(current work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return current.Reconfigure(work.ReconfigureInput{CommandRef: "new-source-revision", Origin: threadcore.OriginHuman, Work: reconfigured})
	}); err != nil || !receipt.Applied {
		t.Fatalf("fixture revision change did not commit: %+v, %v", receipt, err)
	}
	callLocalFactory(ctx, t, session, "work_agent_create", firstArgs, workv1.CodeUnauthorized)
	session = issueFactory("factory-new.json")
	callLocalFactory(ctx, t, session, "work_agent_create", map[string]any{"command_id": "agent-over", "name": "Budget still exhausted"}, workv1.CodeFactoryLimit)
	callLocalFactory(ctx, t, session, "work_agent_create_work", overWork, workv1.CodeFactoryLimit)
	if replay := callLocalFactory(ctx, t, session, "work_agent_create_work", firstWorkArgs, ""); replay.ID != firstWork.ID || !replay.Replayed {
		t.Fatalf("local Work replay changed across revision, credential and restart: %+v", replay)
	}

	file := filepath.Join(dir, "child.json")
	requireAgentCLI(ctx, t, "agent-grant", "issue", "--work", firstWork.ID, "--participant", first.ID, "--recipients", second.ID, "--credential-file", file)
	child := connectScopedAgentTest(ctx, t, dir, file)
	list, err := child.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 2 {
		t.Fatalf("created member inherited factory or coordinator tools: %+v, %v", list, err)
	}
	reply, err := child.CallTool(ctx, &mcp.CallToolParams{Name: "work_agent_post", Arguments: map[string]any{
		"command_id": "child-post", "recipient_id": second.ID, "text": "Peer note from the newly created local agent.",
	}})
	if err != nil || reply.IsError {
		t.Fatalf("created local agent could not use separately granted membership: %+v, %v", reply, err)
	}
	completeFactoryWorkWithNativeAgents(ctx, t, dir, firstWork.ID, second.ID, first.ID, child)
	completed, err := store.Load(ctx, firstWork.ID)
	if err != nil {
		t.Fatal(err)
	}
	root, ok := completed.Item("factory-root")
	if !ok || root.State != work.ItemDone || completed.Cooperator() != second.ID || completed.Work.RepresentativeID != first.ID || len(completed.Attempts) != 2 {
		t.Fatalf("factory Work did not persist its accepted result and owner-selected cooperator: root=%+v Work=%+v", root, completed.Work)
	}
	const stopSource = "stop-factory-source"
	if receipt, _, err := store.Apply(ctx, sourceWork, stopSource, stopSource, func(current work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return current.StopWork(work.StopWorkInput{CommandRef: stopSource, Origin: threadcore.OriginHuman, ActorID: "owner"})
	}); err != nil || !receipt.Applied {
		t.Fatalf("owner did not stop the original Work: %+v, %v", receipt, err)
	}
	callLocalFactory(ctx, t, session, "work_agent_create_work", overWork, "invalid_transition")
	callLocalFactory(ctx, t, session, "work_agent_create", map[string]any{"command_id": "post-stop-agent", "name": "Stopped"}, "invalid_transition")
	if repeated := callLocalFactory(ctx, t, session, "work_agent_create_work", firstWorkArgs, ""); repeated.ID != firstWork.ID || !repeated.Replayed {
		t.Fatalf("stopping the original Work changed a completed creation: %+v", repeated)
	}
	requireAgentCLI(ctx, t, "agent-grant", "revoke", "--work", sourceWork, "--participant", "lead")
	callLocalFactory(ctx, t, session, "work_agent_create_work", firstWorkArgs, workv1.CodeUnauthorized)
	assertFactoryRows(ctx, t, dir, store, secondWork.ID)
}

func completeFactoryWorkWithNativeAgents(ctx context.Context, t *testing.T, dir, workID, cooperator, representative string, oldSession *mcp.ClientSession) {
	t.Helper()
	change := func(owner, current, revision, actor, command, wantCode string) *workv1.Receipt {
		t.Helper()
		var out, diagnostics strings.Builder
		code := run(ctx, []string{
			"register", "--work", workID, "--owner", owner, "--expect-revision", current,
			"--config-revision", revision, "--local-cooperator", actor, "--command-id", command,
		}, &out, &diagnostics)
		var answer workv1.Response
		if err := json.Unmarshal([]byte(out.String()), &answer); err != nil {
			t.Fatalf("local configuration reply: exit=%d, %s, %v", code, diagnostics.String(), err)
		}
		if wantCode != "" {
			if code == exitOK || answer.Error == nil || answer.Error.Code != wantCode {
				t.Fatalf("local configuration exit=%d, error=%v, want %s", code, answer.Error, wantCode)
			}
			return nil
		}
		if code != exitOK || answer.Receipt == nil || !answer.Receipt.Applied {
			t.Fatalf("local cooperator change: exit=%d, %+v, %s", code, answer, diagnostics.String())
		}
		return answer.Receipt
	}
	change("other-owner", "v1", "v2", cooperator, "foreign-owner", "forbidden")
	change("owner", "v1", "v2", representative, "select-representative", "invalid")
	first := change("owner", "v1", "v2", cooperator, "select-cooperator", "")
	replay := change("owner", "v1", "v2", cooperator, "select-cooperator", "")
	if !replay.Replayed || first.FirstSeq == 0 || first.FirstSeq != replay.FirstSeq {
		t.Fatalf("local cooperator selection lacks deterministic journal replay: %+v, %+v", first, replay)
	}
	change("owner", "v1", "v3", cooperator, "stale-selection", "stale_revision")
	change("owner", "v2", "v1", cooperator, "reuse-revision", "conflict")
	old, err := oldSession.CallTool(ctx, &mcp.CallToolParams{Name: "work_agent_post", Arguments: map[string]any{
		"command_id": "old-member", "recipient_id": cooperator, "text": "Retired credential.",
	}})
	if err != nil || !old.IsError {
		t.Fatalf("old credential survived local configuration change: %+v, %v", old, err)
	}

	issue := func(actor, recipient, fileName string, coordinate bool) *mcp.ClientSession {
		t.Helper()
		file := filepath.Join(dir, fileName)
		args := []string{
			"agent-grant", "issue", "--work", workID, "--participant", actor, "--recipients", recipient,
			"--execute-own-tasks", "--credential-file", file,
		}
		if coordinate {
			args = append(args, "--coordinate")
		}
		requireAgentCLI(ctx, t, args...)
		return connectScopedAgentTest(ctx, t, dir, file)
	}
	lead := issue(cooperator, representative, "factory-cooperator.json", true)
	worker := issue(representative, cooperator, "factory-executor.json", false)
	localFixtureTask(ctx, t, workID, "factory-root", cooperator)
	page := coordinationPage(ctx, t, lead)
	if len(page.Items) != 1 || page.Items[0].ID != "factory-root" || !page.Items[0].Delegate {
		t.Fatalf("factory-root was not exposed to the owner-selected local cooperator: %+v", page)
	}
	localCoordinationCommand(ctx, t, lead, "work_agent_delegate", map[string]any{
		"command_id": "factory-part", "parent_id": "factory-root", "expected_revision": page.Items[0].Revision,
		"target_id": representative, "goal": "Read our stored material.",
	}, "")
	complete := func(session *mcp.ClientSession, id, result string) string {
		t.Helper()
		ready := localReadyItems(ctx, t, session)
		if len(ready) != 1 {
			t.Fatalf("expected one ready work item for %s: %+v", id, ready)
		}
		claim := localExecutionCall(ctx, t, session, "work_agent_claim", claimLocalArgs(id+"-claim", ready[0]), "").AgentClaim
		if claim == nil || !claim.Current {
			t.Fatalf("native client cannot claim factory item %s: %+v", id, claim)
		}
		localExecutionCall(ctx, t, session, "work_agent_submit", map[string]any{
			"execution_request_id": claim.ExecutionRequestID, "command_id": id + "-submit", "text": result,
		}, "")
		localFixtureAccept(ctx, t, workID, claim.ItemID)
		return claim.ItemID
	}
	complete(worker, "factory-worker", "The stored material confirms the requested fact.")
	if id := complete(lead, "factory-final", "The requested fact is confirmed."); id != "factory-root" {
		t.Fatalf("native cooperator resumed the wrong task: %q", id)
	}
}

func raceLocalFactoryBudget(ctx context.Context, t *testing.T, session *mcp.ClientSession) *workv1.AgentCreation {
	t.Helper()
	type result struct {
		value *mcp.CallToolResult
		err   error
	}
	out := make(chan result, 2)
	for _, id := range []string{"agent-2", "agent-3"} {
		go func() {
			value, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name:      "work_agent_create",
				Arguments: map[string]any{"command_id": id, "name": "Local worker " + id},
			})
			out <- result{value: value, err: err}
		}()
	}
	var winner *workv1.AgentCreation
	var refused int
	for range 2 {
		call := <-out
		answer := factoryToolAnswer(t, call.value, call.err)
		switch {
		case answer.AgentCreation != nil && answer.Error == nil:
			if winner != nil {
				t.Fatal("two concurrent callers took one remaining creation slot")
			}
			winner = answer.AgentCreation
		case answer.Error != nil && answer.Error.Code == workv1.CodeFactoryLimit:
			refused++
		default:
			t.Fatalf("unexpected result at local factory cap: %+v", answer)
		}
	}
	if winner == nil || refused != 1 {
		t.Fatalf("local factory cap winner=%v refusals=%d", winner, refused)
	}
	return winner
}

func callLocalFactory(ctx context.Context, t *testing.T, session *mcp.ClientSession, tool string, args map[string]any, wantCode string) *workv1.AgentCreation {
	t.Helper()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	answer := factoryToolAnswer(t, result, err)
	if wantCode != "" {
		if !result.IsError || answer.Error == nil || answer.Error.Code != wantCode || answer.AgentCreation != nil {
			t.Fatalf("%s error %v, want %s and no creation", tool, answer.Error, wantCode)
		}
		return nil
	}
	if result.IsError || answer.Error != nil || answer.AgentCreation == nil || answer.AgentCreation.ID == "" {
		t.Fatalf("%s missing local creation: %+v", tool, answer)
	}
	return answer.AgentCreation
}

func factoryToolAnswer(t *testing.T, result *mcp.CallToolResult, err error) workv1.Response {
	t.Helper()
	if err != nil || len(result.Content) != 1 {
		t.Fatalf("local factory tool did not answer: %v", err)
	}
	content, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatal("local factory tool returned no JSON")
	}
	var response struct {
		Answer workv1.Response `json:"answer"`
	}
	if err := json.Unmarshal([]byte(content.Text), &response); err != nil {
		t.Fatal(err)
	}
	return response.Answer
}

func assertFactoryRows(ctx context.Context, t *testing.T, dir string, store *worksqlite.Store, ids ...string) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, "work.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var agents, receipts int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM local_agent_definitions),
		(SELECT COUNT(*) FROM local_factory_receipts)`).Scan(&agents, &receipts); err != nil || agents != 2 || receipts != 4 {
		t.Fatalf("factory wrote %d agent rows, %d creation receipts: %v", agents, receipts, err)
	}
	works, err := store.Works(ctx)
	if err != nil || len(works) != 3 {
		t.Fatalf("factory wrote extra Works: %v, %v", works, err)
	}
	for _, id := range ids {
		st, err := store.Load(ctx, id)
		if err != nil || !st.Work.LocalOnly || st.Work.LocalCooperatorID != "" || len(st.Work.Participants) != 2 {
			t.Fatalf("created Work %q is out of scope: %+v, %v", id, st.Work, err)
		}
		events, err := store.JournalEvents(ctx, id, 1, 1)
		if err != nil || len(events) != 1 || events[0].Origin != string(threadcore.OriginAgent) {
			t.Fatalf("created Work %q lacks agent provenance: %+v, %v", id, events, err)
		}
	}
	if pending, err := store.Pending(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("local factory leaked to Core outbox: %d, %v", len(pending), err)
	}
}
