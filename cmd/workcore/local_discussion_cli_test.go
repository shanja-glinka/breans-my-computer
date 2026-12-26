package main

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contract"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localdiscussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

func TestLocalDiscussionNativeStandaloneRoundsAndQuietPlan(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	dir := agentTestDataDir(t)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	closeCore := startStandalonePlanCore(ctx, t, cfg)
	credentials := map[string]string{}
	for _, actor := range []string{"owner", "human", "alice", "bob"} {
		path := filepath.Join(dir, actor+".json")
		requireAgentCLI(ctx, t, "discussion-credential", "--discussion", "private-topic", "--actor", actor, "--credential-file", path)
		credentials[actor] = path
	}
	ownerCall := func(actor, request string, call localdiscussionv1.Call, memberFile string) localdiscussionv1.Answer {
		t.Helper()
		raw, err := json.Marshal(call)
		if err != nil {
			t.Fatal(err)
		}
		input := filepath.Join(dir, request+".json")
		if err := os.WriteFile(input, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		args := []string{"discussion", "--credential-file", credentials[actor], "--input-file", input, "--request-id", request}
		if memberFile != "" {
			args = append(args, "--member-credential-file", memberFile)
		}
		var stdout, stderr strings.Builder
		if code := run(ctx, args, &stdout, &stderr); code != exitOK {
			t.Fatalf("Discussion owner action exited %d: %s %s", code, stdout.String(), stderr.String())
		}
		var resp workv1.Response
		if err := json.Unmarshal([]byte(stdout.String()), &resp); err != nil || resp.LocalDiscussion == nil {
			t.Fatalf("Discussion CLI response: %s, %v", stdout.String(), err)
		}
		return *resp.LocalDiscussion
	}
	create := localdiscussionv1.Call{Action: "create", Title: "Test topic", RLimit: 1}
	ownerCall("owner", "create", create, "")
	if replay := ownerCall("owner", "create", create, ""); !replay.Replayed {
		t.Fatalf("bootstrap not replayed: %+v", replay)
	}
	ownerCall("owner", "grant-human", localdiscussionv1.Call{Action: "grant", MemberID: "human", MemberKind: "human"}, credentials["human"])
	ownerCall("owner", "grant-alice", localdiscussionv1.Call{Action: "grant", MemberID: "alice", MemberKind: "agent", PlanUntilMS: time.Now().Add(5 * time.Minute).UnixMilli(), PlanMaxRuns: 2, EventKey: "local-ready"}, credentials["alice"])
	ownerCall("owner", "grant-bob", localdiscussionv1.Call{Action: "grant", MemberID: "bob", MemberKind: "agent"}, credentials["bob"])

	alice := connectDiscussionAgentTest(ctx, t, dir, credentials["alice"])
	bob := connectDiscussionAgentTest(ctx, t, dir, credentials["bob"])
	agentCall := func(agent *mcp.ClientSession, request, action string, fields map[string]any, wantCode string) localdiscussionv1.Answer {
		t.Helper()
		args := map[string]any{"request_id": request, "action": action}
		maps.Copy(args, fields)
		result, err := agent.CallTool(ctx, &mcp.CallToolParams{Name: "local_discussion", Arguments: args})
		if err != nil || result.IsError != (wantCode != "") || len(result.Content) != 1 {
			t.Fatalf("Discussion agent %s: %+v, %v", action, result, err)
		}
		var response struct{ Answer *workv1.Response }
		body, ok := result.Content[0].(*mcp.TextContent)
		if !ok || json.Unmarshal([]byte(body.Text), &response) != nil || response.Answer == nil {
			t.Fatalf("Discussion agent %s: malformed result %+v: %v", action, result, body)
		}
		if wantCode != "" {
			if response.Answer.Error == nil || response.Answer.Error.Code != wantCode {
				t.Fatalf("Discussion agent %s: got %+v, want %s", action, response.Answer, wantCode)
			}
			return localdiscussionv1.Answer{}
		}
		if response.Answer.LocalDiscussion == nil {
			t.Fatalf("Discussion agent %s: no answer", action)
		}
		return *response.Answer.LocalDiscussion
	}
	claim := func(agent *mcp.ClientSession, request string, round int) *localdiscussionv1.Task {
		t.Helper()
		out := agentCall(agent, request, "claim_turn", nil, "")
		if out.Task == nil || out.Task.Round != round || out.Task.RLeft != 1-round {
			t.Fatalf("Discussion claim: %+v", out.Task)
		}
		return out.Task
	}
	payload := func(task *localdiscussionv1.Task, stance, text string) map[string]any {
		var reply map[string]any
		if stance != "not_evaluated" {
			reply = map[string]any{"text": text, "addressee": "owner", "decisiveCondition": "Capacity estimate", "sources": []string{"fixture-source"}}
		}
		return map[string]any{"taskId": task.ID, "claimId": task.ClaimID, "result": map[string]any{
			"abstain": reply == nil, "publicReply": reply,
			"position": map[string]string{"stance": stance, "statementType": "hypothesis", "thesis": text, "change": "Revised in this round"},
		}}
	}
	ownerCall("owner", "notice-owner", localdiscussionv1.Call{Action: "human_post", Text: "Owner's deadline constraint."}, "")
	old := claim(alice, "claim-old", 0)
	fresh := ownerCall("human", "notice-human", localdiscussionv1.Call{Action: "human_post", Text: "Member's separate capacity constraint."}, "")
	agentCall(alice, "stale-result", "complete_turn", payload(old, "supports", "Late output"), workv1.CodeFingerprintMismatch)

	// A valid agent credential cannot impersonate a human, whether the caller supplies the agent id or changes it.
	cred, err := readDiscussionCredential(credentials["alice"])
	if err != nil {
		t.Fatal(err)
	}
	forged := localdiscussionv1.Call{Action: "human_post", Text: "Forged human turn"}
	raw, err := json.Marshal(localdiscussionv1.Input{DiscussionID: cred.DiscussionID, Secret: cred.Secret, Call: forged})
	if err != nil {
		t.Fatal(err)
	}
	for _, actor := range []string{"alice", "owner"} {
		resp, err := clientOf(cfg).Do(ctx, workv1.Request{V: workv1.Version, Op: localdiscussionv1.Op, Actor: actor, CommandID: "forged", Payload: raw})
		if err != nil || resp.Error == nil || resp.Error.Code != workv1.CodeUnauthorized {
			t.Fatalf("agent forged a human post as %s: %+v, %v", actor, resp, err)
		}
	}
	due := time.Now().Add(time.Second).UnixMilli()
	plan := map[string]any{"planId": "watch", "text": "Check one authorized local signal.", "dueMs": due}
	agentCall(bob, "forbidden-plan", "schedule", plan, workv1.CodeUnauthorized)
	agentCall(alice, "own-plan", "schedule", plan, "")

	a0 := claim(alice, "alice-zero", 0)
	if a0.CycleID != fresh.ID || len(a0.History) != 2 || a0.History[0].ActorID != "owner" || a0.History[1].ActorID != "human" {
		t.Fatalf("human contributions were not frozen separately: %+v", a0)
	}
	if bad := agentCall(alice, "invalid-pair", "complete_turn", map[string]any{"taskId": a0.ID, "claimId": a0.ClaimID, "result": map[string]any{"abstain": false}}, ""); bad.Status != "invalid" {
		t.Fatalf("partial pair was accepted: %+v", bad)
	}
	a0 = claim(alice, "alice-zero-corrected", 0)
	if a0.Correction == "" {
		t.Fatal("correction was not carried to the second attempt")
	}
	first := agentCall(alice, "alice-initial", "complete_turn", payload(a0, "supports", "Alice supports with stated conditions."), "")
	if first.Status != "accepted" || first.ID == "" {
		t.Fatalf("Alice's linked initial output was not accepted: %+v", first)
	}
	b0 := claim(bob, "bob-zero", 0)
	if b0.CycleID != a0.CycleID || !reflect.DeepEqual(a0.History, b0.History) {
		t.Fatalf("Bob saw Alice's new round-zero output: %+v", b0.History)
	}
	agentCall(bob, "bob-initial", "complete_turn", payload(b0, "objects", "Bob opposes for capacity reasons."), "")
	a1, b1 := claim(alice, "alice-mutual", 1), claim(bob, "bob-mutual", 1)
	if len(a1.History) != 4 || !reflect.DeepEqual(a1.History, b1.History) {
		t.Fatalf("mutual round did not see the same two earlier outputs: %+v", a1.History)
	}

	agentCall(alice, "alice-abstain", "complete_turn", payload(a1, "not_evaluated", ""), "")
	agentCall(bob, "bob-final", "complete_turn", payload(b1, "supports_conditionally", "Bob revised with additional capacity."), "")
	before := ownerCall("owner", "observer-before", localdiscussionv1.Call{Action: "view"}, "").Snapshot
	if before == nil || before.Round != 1 || before.RLeft != 0 || before.State != "done" || len(before.Messages) != 5 || len(before.Positions) != 2 ||
		before.Positions[0].MessageID != first.ID || before.Positions[1].AgentID != "bob" || before.Positions[1].Round != 1 ||
		len(before.RecentPositions) != 4 || before.RecentPositions[1].MessageID != "" ||
		!strings.Contains(string(before.Messages[2].PublicReply), "fixture-source") {
		t.Fatalf("wrong Discussion observation: %+v", before)
	}

	closeCore()
	_ = startStandalonePlanCore(ctx, t, cfg)
	if out := agentCall(alice, "own-plan", "schedule", plan, ""); !out.Replayed {
		t.Fatalf("plan lost its durable receipt after restart: %+v", out)
	}
	ticker := time.NewTicker(30 * time.Millisecond)
	defer ticker.Stop()
	var scheduled *localdiscussionv1.Task
	for scheduled == nil {
		scheduled = agentCall(alice, "plan-claim", "claim_plan", nil, "").Task
		if scheduled == nil {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-ticker.C:
			}
		}
	}
	if scheduled.ID != "watch" || scheduled.CycleID != "" || scheduled.Instructions != plan["text"] {
		t.Fatalf("plan was incorrectly assigned to a cycle: %+v", scheduled)
	}
	quiet := map[string]any{"planId": scheduled.ID, "claimId": scheduled.ClaimID}
	if out := agentCall(alice, "plan-quiet", "quiet", quiet, ""); out.Status != "quiet" {
		t.Fatalf("quiet finish: %+v", out)
	}
	if out := agentCall(alice, "plan-quiet", "quiet", quiet, ""); !out.Replayed {
		t.Fatalf("quiet replay lost its receipt: %+v", out)
	}
	if out := agentCall(alice, "plan-no-repeat", "claim_plan", nil, ""); out.Status != "idle" {
		t.Fatalf("plan woke another turn: %+v", out)
	}
	waiting := agentCall(alice, "watch-event", "schedule", map[string]any{
		"planId": "watch-event", "planKind": "event", "planMaxRuns": 2, "eventKey": "local-ready", "text": "Observe the authorized local event.",
	}, "").Plan
	if waiting == nil || waiting.ArmID == "" || waiting.State != "waiting_event" {
		t.Fatalf("native MCP event did not produce an arm: %+v", waiting)
	}
	signalCall := localdiscussionv1.Call{Action: "signal", PlanID: waiting.ID, ArmID: waiting.ArmID, EventKey: waiting.EventKey}
	ownerCall("owner", "local-ready", signalCall, "")
	event := agentCall(alice, "event-claim", "claim_plan", nil, "").Task
	if event == nil || event.ID != waiting.ID {
		t.Fatalf("native MCP did not receive the owner-authorized event: %+v", event)
	}
	nextArm := agentCall(alice, "event-quiet", "quiet", map[string]any{"planId": event.ID, "claimId": event.ClaimID}, "").Plan
	if nextArm == nil || nextArm.ArmID == waiting.ArmID || nextArm.State != "waiting_event" {
		t.Fatalf("event follow-up has no distinct arm: %+v", nextArm)
	}
	if replay := ownerCall("owner", "local-ready", signalCall, ""); !replay.Replayed || replay.Plan.ArmID != waiting.ArmID {
		t.Fatalf("replayed owner signal did not return the original arm: %+v", replay)
	}
	after := ownerCall("owner", "observer-after", localdiscussionv1.Call{Action: "view"}, "").Snapshot
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("the plan changed the round, positions or public history: before=%+v after=%+v", before, after)
	}
	// Bob's standby for a regular turn must stay quiet while Alice's event wakes her plan standby.
	bobStandby := discussionStandby(ctx, bob, "turn", "bob-unrelated", 400)
	aliceStandby := discussionStandby(ctx, alice, "plan", "alice-event-standby", 2500)
	signalCall.ArmID = nextArm.ArmID
	ownerCall("owner", "local-ready-2", signalCall, "")
	awakened := receiveDiscussionStandby(ctx, t, aliceStandby, "alice-event-standby", false)
	if awakened == nil || awakened.ID != waiting.ID || awakened.CycleID != "" {
		t.Fatalf("owner event did not wake the scoped plan standby: %+v", awakened)
	}
	receiveDiscussionStandby(ctx, t, bobStandby, "bob-unrelated", true)
	if direct := agentCall(alice, "alice-event-standby", "claim_plan", nil, ""); !direct.Replayed || direct.Task.ClaimID != awakened.ClaimID {
		t.Fatalf("the standby request did not retain the same claim: %+v", direct)
	}
	agentCall(alice, "standby-quiet", "quiet", map[string]any{"planId": awakened.ID, "claimId": awakened.ClaimID}, "")
	still := ownerCall("owner", "observer-after-standby", localdiscussionv1.Call{Action: "view"}, "").Snapshot
	if !reflect.DeepEqual(still, before) {
		t.Fatalf("a plan standby changed the public round: %+v", still)
	}

	regular := discussionStandby(ctx, bob, "turn", "bob-turn-standby", 2500)
	posted := ownerCall("human", "targeted-after-wait", localdiscussionv1.Call{Action: "human_post", RecipientID: "bob", Text: "Question for Bob alone."}, "")
	bobTurn := receiveDiscussionStandby(ctx, t, regular, "bob-turn-standby", false)
	if bobTurn == nil || bobTurn.CycleID != posted.ID || bobTurn.Round != 0 || bobTurn.RLeft != 1 {
		t.Fatalf("the targeted human contribution did not open a new bounded cycle: %+v", bobTurn)
	}
	// Switch clients without losing the turn or acquiring a second one.
	short := func(actor, request, input string, want int, flags ...string) *localdiscussionv1.Answer {
		t.Helper()
		var out, diag strings.Builder
		args := append([]string{"--credential-file", credentials[actor], "--request-id", request}, flags...)
		code := discussionCommand(ctx, args, strings.NewReader(input), &out, &diag)
		if code != want {
			t.Fatalf("discussion %s: exit %d: %s %s", request, code, out.String(), diag.String())
		}
		if want != exitOK {
			return nil
		}
		var resp workv1.Response
		if err := json.Unmarshal([]byte(out.String()), &resp); err != nil || resp.LocalDiscussion == nil {
			t.Fatalf("missing discussion answer: %s", out.String())
		}
		return resp.LocalDiscussion
	}
	got := short("bob", "bob-turn-standby", "", exitOK, "--claim-turn")
	// CLI indentation also affects raw public reply JSON inside the history.
	recovered, err := json.Marshal(got.Task)
	original, originalErr := json.Marshal(bobTurn)
	if !got.Replayed || err != nil || originalErr != nil || string(recovered) != string(original) {
		t.Fatalf("CLI failed to recover the MCP turn: %s vs %s", recovered, original)
	}
	flags := []string{"--reply-to", bobTurn.ID, "--claim-id", bobTurn.ClaimID, "--stance", "objects", "--statement-type", "fact"}
	const reply = "The two changes overlap.\nI will move mine."
	short("alice", "wrong-actor", reply, exitRefused, flags...)
	short("bob", "mixed", reply, exitUsage, append(flags, "--claim-turn")...)
	short("bob", "short-reply", "  ", exitUsage, flags...)
	answered := short("bob", "short-reply", reply+"\r\n", exitOK, flags...)
	again := short("bob", "short-reply", reply, exitOK, flags...)
	if answered.Status != "accepted" || !again.Replayed || again.ID != answered.ID {
		t.Fatalf("CLI retry: %+v, %+v", answered, again)
	}
	short("bob", "short-reply", "Changed answer", exitRefused, flags...)
	snap := ownerCall("owner", "after-short", localdiscussionv1.Call{Action: "view"}, "").Snapshot
	last := snap.Messages[len(snap.Messages)-1]
	var pos contract.Position
	if last.ActorID != "bob" || last.Text != reply || last.ID != answered.ID || last.Seq != before.Through+2 ||
		len(snap.Positions) != 2 || snap.Positions[1].MessageID != last.ID || json.Unmarshal(snap.Positions[1].Value, &pos) != nil ||
		pos.Thesis != reply || pos.Stance != contract.StanceObjects || pos.StatementType != contract.StatementFact {
		t.Fatalf("CLI reply and position diverged: %+v", snap)
	}
	t.Log("Native MCP: separate human contributions, blind initial round, linked positions, R=1, persistent plans, scoped standby and timeout.")
}

func TestLocalDiscussionShortReplyValidation(t *testing.T) {
	reply := discussionReply{task: "task", claim: "claim", stance: "supports", kind: "preference"}
	for _, invalid := range []string{"", "\xff", strings.Repeat("x", contract.MaxReplyLength+1), strings.Repeat("x", 10000)} {
		if _, err := reply.action(strings.NewReader(invalid)); err == nil {
			t.Fatal("invalid reply accepted")
		}
	}
	if _, err := reply.action(strings.NewReader(strings.Repeat("🌱", contract.MaxReplyLength) + "\r\n")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []discussionReply{
		{task: "task", stance: "supports", kind: "fact"},
		{task: "task", claim: "claim", stance: "not_evaluated", kind: "fact"},
		{task: "task", claim: "claim", stance: "supports"},
	} {
		if _, err := bad.action(strings.NewReader("Text")); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}

func connectDiscussionAgentTest(ctx context.Context, t *testing.T, dir, path string) *mcp.ClientSession {
	t.Helper()
	process := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNativeDiscussionMCPProcess$")
	process.Env = []string{"BREANS_TEST_DISCUSSION_CREDENTIAL_FILE=" + path, "WORKCORE_DATA_DIR=" + dir}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "outside-discussion-agent", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: process}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestNativeDiscussionMCPProcess(t *testing.T) {
	path := os.Getenv("BREANS_TEST_DISCUSSION_CREDENTIAL_FILE")
	if path == "" {
		return
	}
	os.Exit(run(t.Context(), []string{"discussion-mcp", "--credential-file", path}, os.Stdout, os.Stderr))
}

type discussionStandbyResult struct {
	result *mcp.CallToolResult
	err    error
}

func discussionStandby(ctx context.Context, session *mcp.ClientSession, kind, id string, timeoutMS int) <-chan discussionStandbyResult {
	out := make(chan discussionStandbyResult, 1)
	go func() {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "local_discussion_wait", Arguments: map[string]any{
			"kind": kind, "request_id": id, "timeout_ms": timeoutMS,
		}})
		out <- discussionStandbyResult{result: res, err: err}
	}()
	return out
}

func receiveDiscussionStandby(ctx context.Context, t *testing.T, done <-chan discussionStandbyResult, id string, timeout bool) *localdiscussionv1.Task {
	t.Helper()
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return nil
	case out := <-done:
		if out.err != nil || out.result.IsError || len(out.result.Content) != 1 {
			t.Fatalf("Discussion standby %s: %+v %v", id, out.result, out.err)
		}
		body, ok := out.result.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatalf("Discussion standby %s returned no JSON", id)
		}
		var envelope struct {
			Status    string
			RequestID string `json:"request_id"`
			Answer    *workv1.Response
		}
		if err := json.Unmarshal([]byte(body.Text), &envelope); err != nil {
			t.Fatal(err)
		}
		if timeout {
			if envelope.Status != "timeout" || envelope.RequestID != id || envelope.Answer != nil {
				t.Fatalf("unrelated standby returned a task: %+v", envelope)
			}
			return nil
		}
		if envelope.Answer == nil || envelope.Answer.LocalDiscussion == nil || envelope.Answer.LocalDiscussion.Task == nil {
			t.Fatalf("addressed standby did not claim a turn: %+v", envelope)
		}
		return envelope.Answer.LocalDiscussion.Task
	}
}
