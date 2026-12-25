package workruntime

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// roleWork returns a work with a coordinator on duty, an executor reviewed by a reviewer, and two review rounds.
func roleWork() work.Work {
	return work.Work{
		ID: testWorkID, OwnerID: "owner", RepresentativeID: "lead", ConfigRevision: "asm-1",
		Participants: []work.Participant{
			{ID: "lead", AgentID: "agent-l", Roles: []string{"coordinator"}, DefaultRole: "coordinator"},
			{ID: "dev", AgentID: "agent-d", Roles: []string{"executor", "analyst"}, DefaultRole: "executor"},
			{ID: "rev", AgentID: "agent-r", Roles: []string{"reviewer"}, DefaultRole: "reviewer"},
		},
		Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 3, MaxReviewRounds: 2},
		Roles: []work.RoleSpec{
			{Key: "coordinator", Duty: true}, {Key: "executor", ReviewBy: "reviewer"}, {Key: "analyst"}, {Key: "reviewer"},
		},
	}
}

// registerRoles registers roleWork and confirms its registration.
func (r *rig) registerRoles(t *testing.T) {
	t.Helper()
	res, err := r.reg.Execute(context.Background(), RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: roleWork()})
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("register roles: applied=%v err=%v", res.Receipt.Applied, err)
	}
	r.confirmRegistrations(t)
}

// send accepts a message addressed to the participant as the owner's item.
func (r *rig) send(t *testing.T, cmdID, itemID, to, text string) {
	t.Helper()
	in := work.AcceptMessageInput{ItemID: itemID, MessageID: "msg-" + cmdID, AuthorID: "human", Text: text, AddressedTo: to}
	if res, err := r.command(t, cmdID, "human", threadcore.OriginHuman, in); err != nil || !res.Receipt.Applied {
		t.Fatalf("send %s: applied=%v err=%v", cmdID, res.Receipt.Applied, err)
	}
}

// execOf returns the execution request of the newest attempt of the item.
func (r *rig) execOf(t *testing.T, itemID string) string {
	t.Helper()
	attempts := r.st.states[testWorkID].Attempts
	for _, a := range slices.Backward(attempts) {
		if a.ItemID == itemID {
			return a.ExecutionRequestID
		}
	}
	t.Fatalf("item %q has no attempt", itemID)
	return ""
}

// report records a succeeded report of the attempt whose result is the given text.
func (r *rig) report(t *testing.T, exec, result string) (ResultOutcome, error) {
	t.Helper()
	return r.results.Execute(context.Background(), ResultRequest{
		WorkID: testWorkID, Report: workstate.ExecutionReport{ExecutionRequestID: exec, Status: workstate.ExecutionSucceeded, Result: result},
	})
}

// run schedules and delivers once, so every ready item has a running attempt.
func (r *rig) run(t *testing.T) {
	t.Helper()
	r.schedule(t)
	if res, err := r.deliver.Execute(context.Background()); err != nil || len(res.Failed) != 0 {
		t.Fatalf("deliver: %+v %v", res.Failed, err)
	}
}

// action encodes one action the way a run answers the schema: every field present, unused ones null or empty.
func action(t *testing.T, a workbridgev1.Action) string {
	t.Helper()
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// itemsOfRole lists the items with the role.
func itemsWhere(st work.State, keep func(work.Item) bool) []work.Item {
	var out []work.Item
	for _, it := range st.Items {
		if keep(it) {
			out = append(out, it)
		}
	}
	return out
}

// TestSchemaRunFreezesTheSnapshotAndTheReviewLoopRuns follows D1: the executor submits, an independent reviewer gets
// the review item, asks for changes, the same executor gets the fix item as a child, and a second review approves.
func TestSchemaRunFreezesTheSnapshotAndTheReviewLoopRuns(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.run(t)
	exec1 := r.execOf(t, "item-1")
	snap, ok := r.st.states[testWorkID].AttemptSnapshot(exec1)
	if !ok || snap.Role != "executor" || !snap.Schema || snap.ConfigRevision != "asm-1" || !strings.Contains(snap.Context, "build the feature") {
		t.Fatalf("snapshot of the first attempt = %+v (found %v)", snap, ok)
	}

	out, err := r.report(t, exec1, action(t, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "done v1", Evidence: []string{"go test ok"}}))
	if err != nil || !out.Recorded {
		t.Fatalf("submit: recorded=%v err=%v", out.Recorded, err)
	}
	st := r.st.states[testWorkID]
	reviews := itemsWhere(st, func(it work.Item) bool { return it.ReviewOf == "item-1" })
	if len(reviews) != 1 || reviews[0].AssigneeID != "rev" || reviews[0].Role != "reviewer" {
		t.Fatalf("review items = %+v, want one for rev", reviews)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemSubmitted {
		t.Fatalf("item-1 is %s, want submitted", it.State)
	}

	// The independent reviewer gets the reviewed result in its data layer, then asks for changes.
	r.run(t)
	reviewExec := r.execOf(t, reviews[0].ID)
	rsnap, _ := r.st.states[testWorkID].AttemptSnapshot(reviewExec)
	if rsnap.Role != "reviewer" || !strings.Contains(rsnap.Context, "done v1") {
		t.Fatalf("review snapshot = %+v", rsnap)
	}
	if _, err := r.report(t, reviewExec, action(t, workbridgev1.Action{Action: workbridgev1.ActionReviewVerdict, Verdict: workbridgev1.VerdictChangesRequested, Remarks: "add a test"})); err != nil {
		t.Fatalf("verdict: %v", err)
	}
	fixes := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.FixOf == "item-1" })
	if len(fixes) != 1 || fixes[0].AssigneeID != "dev" || fixes[0].ParentID != "item-1" {
		t.Fatalf("fix items = %+v, want one child of item-1 for the same executor", fixes)
	}

	// The fix is reviewed again and approved.
	r.run(t)
	if _, err := r.report(t, r.execOf(t, fixes[0].ID), action(t, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "done v2"})); err != nil {
		t.Fatalf("fix submit: %v", err)
	}
	reviews = itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.ReviewOf == fixes[0].ID })
	if len(reviews) != 1 {
		t.Fatalf("the fix was not reviewed: %+v", reviews)
	}
	r.run(t)
	if _, err := r.report(t, r.execOf(t, reviews[0].ID), action(t, workbridgev1.Action{Action: workbridgev1.ActionReviewVerdict, Verdict: workbridgev1.VerdictApproved})); err != nil {
		t.Fatalf("approval: %v", err)
	}
	if it := r.item(t, reviews[0].ID); it.State != work.ItemDone {
		t.Fatalf("the review item is %s, want done after its verdict", it.State)
	}
	if it := r.item(t, fixes[0].ID); it.State != work.ItemDone {
		t.Fatalf("the approved fix is %s, want done as the reviewed work", it.State)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemSubmitted {
		t.Fatalf("the original is %s, want submitted for the owner after the fix is approved", it.State)
	}
	// The owner accepts the original, which closes it with the approved result of the fix.
	if res, err := r.command(t, "accept-1", "owner", threadcore.OriginHuman, work.AcceptResultInput{ItemID: "item-1"}); err != nil || !res.Receipt.Applied {
		t.Fatalf("owner acceptance: applied=%v err=%v", res.Receipt.Applied, err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemDone {
		t.Fatalf("after the acceptance the original is %s, want done", it.State)
	}
}

// TestSnapshotStaysFrozenWhileTheWorkMoves checks N3: what the attempt froze at the scheduling does not change when
// the work moves on (a new item, the next delivery pass), so a resend builds the same body from AttemptSnapshot.
func TestSnapshotStaysFrozenWhileTheWorkMoves(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.schedule(t)
	exec := r.execOf(t, "item-1")
	frozen, _ := r.st.states[testWorkID].AttemptSnapshot(exec)

	r.send(t, "c2", "item-2", "dev", "and another feature")
	if res, err := r.deliver.Execute(context.Background()); err != nil || len(res.Failed) != 0 {
		t.Fatalf("deliver: %+v %v", res.Failed, err)
	}
	r.exec.failStart[exec] = 1
	r.run(t)
	again, _ := r.st.states[testWorkID].AttemptSnapshot(exec)
	if again != frozen {
		t.Fatalf("snapshot moved with the work:\n%+v\n%+v", again, frozen)
	}

	twin := newRig()
	twin.registerRoles(t)
	twin.send(t, "c1", "item-1", "dev", "build the feature")
	twin.schedule(t)
	other, _ := twin.st.states[testWorkID].AttemptSnapshot(twin.execOf(t, "item-1"))
	if other != frozen {
		t.Fatalf("the same state froze other bytes:\n%q\n%q", other.Context, frozen.Context)
	}
}

// TestInvalidActionOutputFailsTheAttemptAndKeepsTheRawText checks N1: every output that does not pass the checks
// fails the attempt with invalid_action_output, counts one attempt, keeps the raw text as history, and the item is ready
// again.
func TestInvalidActionOutputFailsTheAttemptAndKeepsTheRawText(t *testing.T) {
	manyParts := make([]workbridgev1.DelegatedPart, work.MaxDelegatedParts+1)
	for i := range manyParts {
		manyParts[i] = workbridgev1.DelegatedPart{Goal: "g", AssigneeID: "dev"}
	}
	cases := map[string]string{
		"plain text":               "I finished the work, here is the summary",
		"unknown action":           `{"action":"teleport"}`,
		"unknown field":            `{"action":"submit","text":"x","mood":"good"}`,
		"two objects":              `{"action":"submit","text":"x"}{"action":"submit","text":"y"}`,
		"empty submit":             `{"action":"submit"}`,
		"ask without a question":   `{"action":"ask","text":"x"}`,
		"delegate without parts":   `{"action":"delegate","text":"x","parts":[]}`,
		"handover without target":  `{"action":"propose_handover","text":"x"}`,
		"verdict without verdict":  `{"action":"review_verdict","remarks":"x"}`,
		"oversized unused field":   `{"action":"submit","text":"x","remarks":"` + strings.Repeat("a", work.MaxTextBytes+1) + `"}`,
		"too many parts":           action(t, workbridgev1.Action{Action: workbridgev1.ActionDelegate, Parts: manyParts}),
		"oversized text":           action(t, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: strings.Repeat("a", work.MaxTextBytes+1)}),
		"too much evidence":        action(t, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "x", Evidence: make([]string, work.MaxEvidenceItems+1)}),
		"unknown target":           action(t, workbridgev1.Action{Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{Goal: "g", AssigneeID: "nobody"}}}),
		"verdict outside a review": action(t, workbridgev1.Action{Action: workbridgev1.ActionReviewVerdict, Verdict: workbridgev1.VerdictApproved}),
	}
	for name, output := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig()
			r.registerRoles(t)
			r.send(t, "c1", "item-1", "dev", "build the feature")
			r.run(t)
			exec := r.execOf(t, "item-1")
			out, err := r.report(t, exec, output)
			if err != nil || !out.Recorded || !out.Receipt.Applied {
				t.Fatalf("report: recorded=%v applied=%v err=%v", out.Recorded, out.Receipt.Applied, err)
			}
			it := r.item(t, "item-1")
			if it.State != work.ItemReady || it.Attempts != 1 || it.FailureReason != work.ReasonInvalidActionOutput {
				t.Fatalf("item = %s attempts=%d reason=%q, want ready, 1, invalid_action_output", it.State, it.Attempts, it.FailureReason)
			}
			var att work.Attempt
			for _, a := range r.st.states[testWorkID].Attempts {
				if a.ExecutionRequestID == exec {
					att = a
				}
			}
			if att.Outcome != work.OutcomeFailed || att.Result != nil || att.RawOutput == "" || !strings.HasPrefix(output, strings.TrimSuffix(att.RawOutput, "…")[:min(len(att.RawOutput), 20)]) {
				t.Fatalf("attempt = outcome %q result %v raw %d bytes", att.Outcome, att.Result, len(att.RawOutput))
			}
		})
	}
}

// TestInvalidOutputsUseUpTheAttempts checks that invalid output counts in MaxAttempts: after the last one the item
// fails with the reason, and the previous attempt appears in the data layer of the next one.
func TestInvalidOutputsUseUpTheAttempts(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	for i := range 3 {
		r.run(t)
		if i > 0 {
			snap, _ := r.st.states[testWorkID].AttemptSnapshot(r.execOf(t, "item-1"))
			if !strings.Contains(snap.Context, "not an action") {
				t.Fatalf("attempt %d does not see the raw output of the previous one: %q", i+1, snap.Context)
			}
		}
		if _, err := r.report(t, r.execOf(t, "item-1"), "not an action"); err != nil {
			t.Fatalf("report %d: %v", i+1, err)
		}
	}
	if it := r.item(t, "item-1"); it.State != work.ItemFailed || it.FailureReason != work.ReasonInvalidActionOutput {
		t.Fatalf("item = %s %q, want failed with invalid_action_output", it.State, it.FailureReason)
	}
}

// TestPlainTextIsASubmitOnlyForARunWithoutTheSchema checks N1 from both sides: the same text submits for a work
// registered without roles, and fails a run that was sent with the schema.
func TestPlainTextIsASubmitOnlyForARunWithoutTheSchema(t *testing.T) {
	legacy := newRig()
	legacy.register(t)
	legacy.accept(t, "accept-1", "msg-1")
	legacy.schedule(t)
	if _, err := legacy.report(t, legacy.execID(t), "summary"); err != nil {
		t.Fatal(err)
	}
	if it := legacy.item(t, "item-1"); it.State != work.ItemSubmitted {
		t.Fatalf("legacy item is %s, want submitted", it.State)
	}
	snap, _ := legacy.st.states[testWorkID].AttemptSnapshot(legacy.execID(t))
	if snap.Schema || snap.Role != "" || snap.Context != "" {
		t.Fatalf("a work without roles froze a schema run: %+v", snap)
	}

	roles := newRig()
	roles.registerRoles(t)
	roles.send(t, "c1", "item-1", "dev", "build")
	roles.schedule(t)
	if _, err := roles.report(t, roles.execOf(t, "item-1"), "summary"); err != nil {
		t.Fatal(err)
	}
	if it := roles.item(t, "item-1"); it.State == work.ItemSubmitted {
		t.Fatal("plain text submitted a run that was sent with the schema")
	}
}

// TestAskDelegateAndHandoverActions follows the other kinds of action: an ask suspends the attempt with a question, a
// delegation creates children for the targets, and the handover actions change the lead and end the attempt.
func TestAskDelegateAndHandoverActions(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.run(t)
	if _, err := r.report(t, r.execOf(t, "item-1"), action(t, workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "which database?"})); err != nil {
		t.Fatal(err)
	}
	it := r.item(t, "item-1")
	if it.State != work.ItemWaiting || it.WaitReason != work.WaitQuestion || len(r.st.states[testWorkID].Questions) != 1 {
		t.Fatalf("after ask: %s/%s, questions %d", it.State, it.WaitReason, len(r.st.states[testWorkID].Questions))
	}

	r.send(t, "c2", "item-2", "dev", "split the work")
	r.run(t)
	parts := []workbridgev1.DelegatedPart{{Goal: "analyse", AssigneeID: "dev", Role: "analyst"}, {Goal: "coordinate", AssigneeID: "lead"}}
	if _, err := r.report(t, r.execOf(t, "item-2"), action(t, workbridgev1.Action{Action: workbridgev1.ActionDelegate, Parts: parts})); err != nil {
		t.Fatal(err)
	}
	children := itemsWhere(r.st.states[testWorkID], func(c work.Item) bool { return c.ParentID == "item-2" })
	if len(children) != 2 || children[0].Role != "analyst" || children[1].AssigneeID != "lead" {
		t.Fatalf("children = %+v", children)
	}
	if parent := r.item(t, "item-2"); parent.State != work.ItemWaiting || parent.WaitReason != work.WaitDependency {
		t.Fatalf("parent after delegating: %s/%s", parent.State, parent.WaitReason)
	}

	// A lead hands item-3 over to dev, who accepts: both attempts end with a result.
	r = newRig()
	r.registerRoles(t)
	r.send(t, "c3", "item-3", "lead", "coordinate it")
	r.run(t)
	propose := action(t, workbridgev1.Action{Action: workbridgev1.ActionProposeHandover, HandoverTo: "dev", Text: "dev knows it better"})
	if _, err := r.report(t, r.execOf(t, "item-3"), propose); err != nil {
		t.Fatal(err)
	}
	if it := r.item(t, "item-3"); it.HandoverTo != "dev" || it.State != work.ItemSubmitted {
		t.Fatalf("after propose: handover to %q, %s", it.HandoverTo, it.State)
	}
	r.send(t, "c4", "item-4", "dev", "take item-3")
	r.run(t)
	if _, err := r.report(t, r.execOf(t, "item-4"), action(t, workbridgev1.Action{Action: workbridgev1.ActionAcceptHandover})); err != nil {
		t.Fatal(err)
	}
	if it := r.item(t, "item-3"); it.LeadID != "dev" || it.HandoverTo != "" {
		t.Fatalf("after accept: lead %q handover %q, want dev and none", it.LeadID, it.HandoverTo)
	}
	if it := r.item(t, "item-4"); it.State != work.ItemSubmitted {
		t.Fatalf("the accepting attempt did not end with a result: %s", it.State)
	}
}

// TestActionReportIsAReceiptReplay checks that the same report of an action runs the transition once and a replay
// returns the stored receipt.
func TestActionReportIsAReceiptReplay(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build")
	r.run(t)
	exec := r.execOf(t, "item-1")
	output := action(t, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "done"})
	if _, err := r.report(t, exec, output); err != nil {
		t.Fatal(err)
	}
	runs := r.st.runs
	again, err := r.report(t, exec, output)
	if err != nil || !again.Receipt.Replayed || r.st.runs != runs {
		t.Fatalf("replay: replayed=%v runs=%d want %d err=%v", again.Receipt.Replayed, r.st.runs, runs, err)
	}
}
