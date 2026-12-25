package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestNativeReviewerRequestsChangesAndApprovesOwnClaim(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	store, _ := openAgentPostTestCore(ctx, t, dir, cfg)
	const id = "native-review"
	registerLocalFixture(ctx, t, dir, workv1.WorkConfig{
		ID: id, OwnerID: "owner", RepresentativeID: "writer", LocalOnly: true, ConfigRevision: "v1",
		Participants: []workv1.Participant{
			{ID: "writer", AgentID: "agent-writer", Roles: []string{"draft"}, DefaultRole: "draft"},
			{ID: "reviewer", AgentID: "agent-reviewer", Roles: []string{"review"}, DefaultRole: "review"},
		},
		LocalRoles: []workv1.LocalRole{{Key: "draft", ReviewBy: "review"}, {Key: "review"}},
		Limits:     workv1.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 2, MaxReviewRounds: 1},
	})
	writer := nativeTestMember(ctx, t, dir, id, "writer", "writer.json", "--execute-own-tasks")
	reviewer := nativeTestMember(ctx, t, dir, id, "reviewer", "reviewer.json", "--execute-own-tasks")
	localFixtureTask(ctx, t, id, "reviewed", "writer")
	draft := nativeTestClaim(ctx, t, writer, "write", false)
	submitNative(ctx, t, writer, draft, "write-result", "The source is available.", "")
	if len(localReadyItems(ctx, t, writer)) != 0 {
		t.Fatal("result author can claim its own review")
	}
	initialReview := nativeTestClaim(ctx, t, reviewer, "review-first", true)
	if !strings.Contains(initialReview.Context, "The source is available.") {
		t.Fatal("review claim lacks the actual submitted result")
	}
	verdict := map[string]any{
		"command_id": "request-fix", "execution_request_id": initialReview.ExecutionRequestID,
		"verdict": work.VerdictChangesRequested, "remarks": "Give the exact page.",
	}
	localExecutionCall(ctx, t, writer, "work_agent_review", verdict, "forbidden")
	submitNative(ctx, t, reviewer, initialReview, "wrong-review-mode", "Never submit a plain review result.", "invalid_transition")
	localExecutionCall(ctx, t, reviewer, "work_agent_review", verdict, "")
	if replay := localExecutionCall(ctx, t, reviewer, "work_agent_review", verdict, ""); !replay.Receipt.Replayed {
		t.Fatal("repeating the native verdict did not return its receipt")
	}
	fix := nativeTestClaim(ctx, t, writer, "write-fix", false)
	if !strings.Contains(fix.Goal, "Give the exact page.") {
		t.Fatal("review remarks did not become the goal of the fix")
	}
	submitNative(ctx, t, writer, fix, "fixed-result", "The source appears on page 8.", "")
	fixReview := nativeTestClaim(ctx, t, reviewer, "review-fix", true)
	localExecutionCall(ctx, t, reviewer, "work_agent_review", map[string]any{
		"command_id": "approve-fix", "execution_request_id": fixReview.ExecutionRequestID, "verdict": work.VerdictApproved,
	}, "")
	localFixtureAccept(ctx, t, id, draft.ItemID)
	state, err := store.Load(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	root, found := state.Item(draft.ItemID)
	if !found || root.State != work.ItemDone || len(state.Attempts) != 4 {
		t.Fatalf("review roles did not complete their expected chain: item=%+v attempts=%d", root, len(state.Attempts))
	}
	if pending, err := store.Pending(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("a local review entered the Core outbox: pending=%d err=%v", len(pending), err)
	}
}

func TestNativeClaimInboxStartsAtReplacedIdentityBoundary(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	store, _ := openAgentPostTestCore(ctx, t, dir, cfg)
	const id = "native-identity-replacement"
	registerLocalCoordinationFixture(ctx, t, dir, id)
	grantSender := func(file string) *mcp.ClientSession {
		t.Helper()
		path := filepath.Join(dir, file)
		requireAgentCLI(ctx, t, "agent-grant", "issue", "--work", id, "--participant", "lead", "--recipients", "first,second", "--credential-file", path)
		return connectScopedAgentTest(ctx, t, dir, path)
	}
	post := func(sender *mcp.ClientSession, target, ref, text string) {
		t.Helper()
		localExecutionCall(ctx, t, sender, "work_agent_post", map[string]any{
			"command_id": ref, "recipient_id": target, "text": text,
		}, "")
	}
	old := grantSender("sender-old.json")
	post(old, "first", "private-old", "PRIVATE-TO-OLD-AGENT")
	post(old, "second", "continuity", "UNREAD-FOR-SAME-AGENT")
	current, err := store.Load(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	updated := current.Work
	updated.ConfigRevision = "v2"
	for i := range updated.Participants {
		if updated.Participants[i].ID == "first" {
			updated.Participants[i].AgentID = "replacement-agent"
		}
	}
	if res, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{
		CommandID: "replace-native-identity", Origin: threadcore.OriginHuman, Work: updated, Reconfigure: true,
	}); err != nil || !res.Receipt.Applied {
		t.Fatalf("identity replacement failed: %+v %v", res.Receipt, err)
	}
	post(grantSender("sender-new.json"), "first", "private-new", "VISIBLE-TO-NEW-AGENT")
	first := nativeTestMember(ctx, t, dir, id, "first", "replacement.json", "--execute-own-tasks")
	second := nativeTestMember(ctx, t, dir, id, "second", "same-agent.json", "--execute-own-tasks")
	localFixtureTask(ctx, t, id, "replacement-task", "first")
	localFixtureTask(ctx, t, id, "same-agent-task", "second")
	newClaim := nativeTestClaim(ctx, t, first, "replacement-claim", false)
	if strings.Contains(newClaim.Context, "PRIVATE-TO-OLD-AGENT") || !strings.Contains(newClaim.Context, "VISIBLE-TO-NEW-AGENT") {
		t.Fatal("replacement saw an old message or did not receive its own new message")
	}
	sameClaim := nativeTestClaim(ctx, t, second, "same-agent-claim", false)
	if !strings.Contains(sameClaim.Context, "UNREAD-FOR-SAME-AGENT") {
		t.Fatal("reconfiguration lost the retained identity's unread message")
	}
}

func nativeTestMember(ctx context.Context, t *testing.T, dir, id, member, file string, flags ...string) *mcp.ClientSession {
	t.Helper()
	path := filepath.Join(dir, file)
	args := []string{"agent-grant", "issue", "--work", id, "--participant", member, "--credential-file", path}
	requireAgentCLI(ctx, t, append(args, flags...)...)
	return connectScopedAgentTest(ctx, t, dir, path)
}

func nativeTestClaim(ctx context.Context, t *testing.T, session *mcp.ClientSession, ref string, review bool) *workv1.AgentClaim {
	t.Helper()
	ready := localReadyItems(ctx, t, session)
	if len(ready) != 1 || ready[0].Review != review {
		t.Fatalf("expected one ready item with review=%v: %+v", review, ready)
	}
	claim := localExecutionCall(ctx, t, session, "work_agent_claim", claimLocalArgs(ref, ready[0]), "").AgentClaim
	if claim == nil || claim.Status != workv1.AgentClaimAcquired || !claim.Current || claim.Review != review {
		t.Fatalf("native claim missing or has the wrong type: %+v", claim)
	}
	return claim
}

func submitNative(ctx context.Context, t *testing.T, session *mcp.ClientSession, claim *workv1.AgentClaim, ref, text, wantCode string) {
	t.Helper()
	localExecutionCall(ctx, t, session, "work_agent_submit", map[string]any{
		"command_id": ref, "execution_request_id": claim.ExecutionRequestID, "text": text,
	}, wantCode)
}
