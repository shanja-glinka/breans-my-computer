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
)

func TestFactoryLocalInvitationJoinsExistingWorkThroughScopedMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	_, closeCore := openAgentPostTestCore(ctx, t, dir, cfg)
	const source = "invitation-source"
	registerLocalCoordinationFixture(ctx, t, dir, source)
	registerLocalCoordinationFixture(ctx, t, dir, "unrelated-local-work")
	issue := func(workID, actor, recipient, fileName string, extra ...string) *mcp.ClientSession {
		t.Helper()
		file := filepath.Join(dir, fileName)
		args := []string{"agent-grant", "issue", "--work", workID, "--participant", actor, "--recipients", recipient, "--credential-file", file}
		requireAgentCLI(ctx, t, append(args, extra...)...)
		return connectScopedAgentTest(ctx, t, dir, file)
	}
	creator := issue(source, "lead", "first", "creator.json", "--create-agents", "3", "--create-works", "2", "--invite-local-agents", "1")
	other := issue(source, "first", "lead", "other.json", "--create-agents", "1")
	create := func(session *mcp.ClientSession, name string) string {
		t.Helper()
		return callLocalFactory(ctx, t, session, "work_agent_create", map[string]any{"command_id": name, "name": name, "instructions": "Instructions for " + name}, "").ID
	}
	lead := create(creator, "representative")
	peer := create(creator, "original collaborator")
	newcomer := create(creator, "new member")
	foreign := create(other, "foreign member")
	team := []string{lead, peer}
	createWork := func(ref string, members []string) string {
		t.Helper()
		return callLocalFactory(ctx, t, creator, "work_agent_create_work", map[string]any{
			"command_id": ref, "agent_ids": members, "representative_agent_id": lead,
		}, "").ID
	}
	first := createWork("first-work", team)
	second := createWork("second-work", []string{lead})
	old := issue(first, peer, lead, "old-peer.json", "--read-inbox")
	localFixtureTask(ctx, t, first, "existing-task", peer)

	invite := func(session *mcp.ClientSession, target, actor, revision, ref, wantCode string) *workv1.AgentCreation {
		t.Helper()
		return callLocalFactory(ctx, t, session, "work_agent_invite", map[string]any{
			"command_id": ref, "target_work_id": target, "agent_id": actor, "expected_config_revision": revision,
		}, wantCode)
	}
	invite(creator, "unrelated-local-work", newcomer, "v1", "foreign-work", workv1.CodeUnauthorized)
	invite(creator, first, foreign, "v1", "foreign-agent", workv1.CodeUnauthorized)
	invite(creator, first, newcomer, "old-revision", "stale", "stale_revision")
	invite(creator, first, lead, "v1", "existing-member", "conflict")
	ref := "admit-newcomer"
	joined := invite(creator, first, newcomer, "v1", ref, "")
	if joined.ID != newcomer || joined.ConfigRevision == "" || joined.ConfigRevision == "v1" || joined.Replayed {
		t.Fatalf("no durable membership revision: %+v", joined)
	}
	if replay := invite(creator, first, newcomer, "v1", ref, ""); replay.ConfigRevision != joined.ConfigRevision || !replay.Replayed {
		t.Fatalf("invitation replay changed the original revision: %+v", replay)
	}
	invite(creator, second, newcomer, "v1", ref, workv1.CodeFingerprintMismatch)
	invite(creator, second, newcomer, "v1", "over-invite-cap", workv1.CodeFactoryLimit)
	retired, err := old.CallTool(ctx, &mcp.CallToolParams{Name: "work_agent_inbox"})
	if err != nil || !retired.IsError {
		t.Fatalf("new roster left a stale credential active: %+v, %v", retired, err)
	}
	assertNoInvitedCredential(ctx, t, cfg, first, newcomer)

	closeCore()
	store, _ := openAgentPostTestCore(ctx, t, dir, cfg)
	creator = issue(source, "lead", "first", "creator-rotated.json", "--invite-local-agents", "1")
	if replay := invite(creator, first, newcomer, "v1", ref, ""); replay.ConfigRevision != joined.ConfigRevision || !replay.Replayed {
		t.Fatalf("invitation replay changed after restart and credential rotation: %+v", replay)
	}
	invite(creator, second, newcomer, "v1", "over-invite-cap", workv1.CodeFactoryLimit)
	firstState, err := store.Load(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	item, found := firstState.Item("existing-task")
	if firstState.Work.ConfigRevision != joined.ConfigRevision || firstState.Work.RepresentativeID != lead || len(firstState.Work.Participants) != 3 || !found || item.AssigneeID != peer {
		t.Fatalf("invitation lost the old roster or its task: %+v %+v", firstState.Work, item)
	}
	secondState, err := store.Load(ctx, second)
	if err != nil || secondState.Work.ConfigRevision != "v1" || len(secondState.Work.Participants) != 1 {
		t.Fatalf("invitation touched other Work: %+v, %v", secondState.Work, err)
	}
	loneFile := filepath.Join(dir, "lone-executor.json")
	requireAgentCLI(ctx, t, "agent-grant", "issue", "--work", second, "--participant", lead, "--credential-file", loneFile, "--execute-own-tasks")
	lone := connectScopedAgentTest(ctx, t, dir, loneFile)
	localFixtureTask(ctx, t, second, "single-member-task", lead)
	ready := localReadyItems(ctx, t, lone)
	if len(ready) != 1 || ready[0].ID != "single-member-task" {
		t.Fatalf("one-member Work cannot access its own task without a posting recipient: %+v", ready)
	}
	lonePost, err := lone.CallTool(ctx, &mcp.CallToolParams{Name: "work_agent_post", Arguments: map[string]any{
		"command_id": "no-posting-right", "recipient_id": newcomer, "text": "Execution-only grant.",
	}})
	if err != nil || !lonePost.IsError {
		t.Fatalf("an execution-only grant could post: %+v, %v", lonePost, err)
	}
	newMember := issue(first, newcomer, peer, "new-member.json", "--read-own-profile")
	assertInvitedOwnProfile(ctx, t, newMember, cfg, filepath.Join(dir, "new-member.json"), first, newcomer, peer)
	note, err := newMember.CallTool(ctx, &mcp.CallToolParams{Name: "work_agent_post", Arguments: map[string]any{
		"command_id": "newcomer-post", "recipient_id": peer, "text": "A note from the invited local member.",
	}})
	if err != nil || note.IsError {
		t.Fatalf("invited member cannot post through the owner's separate grant: %+v, %v", note, err)
	}
	if pending, err := store.Pending(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("local membership created a Core outbox request: %d, %v", len(pending), err)
	}
}

func assertInvitedOwnProfile(ctx context.Context, t *testing.T, session *mcp.ClientSession, cfg config.WorkCoreConfig, credentialFile, workID, newcomer, peer string) {
	t.Helper()
	var answer workv1.Response
	localCoordinationTool(ctx, t, session, "work_agent_profile", nil, false, &answer)
	if p := answer.AgentOwnProfile; p == nil || p.AgentID != newcomer || p.Name != "new member" || p.Instructions != "Instructions for new member" {
		t.Fatalf("new member received the wrong persisted definition: %+v", p)
	}
	rejected, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "work_agent_profile", Arguments: map[string]any{"agent_id": peer}})
	if err == nil && (rejected == nil || !rejected.IsError) {
		t.Fatal("own profile tool accepted a foreign agent selector")
	}
	cred, err := readAgentCredential(credentialFile)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(workv1.AgentOwnProfilePayload{Secret: cred.Secret})
	if err != nil {
		t.Fatal(err)
	}
	spoof, err := clientOf(cfg).Do(ctx, workv1.Request{Op: workv1.OpAgentOwnProfile, WorkID: workID, Actor: peer, Payload: payload})
	if err != nil || spoof.Error == nil || spoof.Error.Code != workv1.CodeUnauthorized || spoof.AgentOwnProfile != nil {
		t.Fatalf("new member credential could read its peer's profile: %+v, %v", spoof, err)
	}
}

func assertNoInvitedCredential(ctx context.Context, t *testing.T, cfg config.WorkCoreConfig, workID, actor string) {
	t.Helper()
	p := workv1.AgentPostPayload{Secret: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", Text: "post without grant", Broadcast: true}
	payload, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := clientOf(cfg).Do(ctx, workv1.Request{Op: workv1.OpAgentPost, WorkID: workID, Actor: actor, CommandID: "ungranted", Payload: payload})
	if err != nil || reply.Error == nil || reply.Error.Code != workv1.CodeUnauthorized || reply.Receipt != nil {
		t.Fatalf("invited agent received authority before owner issuance: %+v, %v", reply, err)
	}
}
