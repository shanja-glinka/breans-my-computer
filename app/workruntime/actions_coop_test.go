package workruntime

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Tests of the turn output of schema v2 (IMPL-067 10B): the messages of a turn, the actions continue, wait, answer and
// accept_request, and the clock of the host. The work of these tests is a coop work: Core announced the cooperation
// protocol when it registered, so its attempts are sent with schema v2.

// coopWork is roleWork without a review loop, marked as a work whose Core announced the cooperation protocol.
func coopWork(coop bool) work.Work {
	w := roleWork()
	w.Coop = coop
	w.Roles = []work.RoleSpec{{Key: "coordinator"}, {Key: "executor"}, {Key: "analyst"}, {Key: "reviewer"}}
	return w
}

// registerCoopWork registers coopWork and confirms its registration.
func (r *rig) registerCoopWork(t *testing.T, coop bool) {
	t.Helper()
	res, err := r.reg.Execute(context.Background(), RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: coopWork(coop)})
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("register coop work: applied=%v err=%v", res.Receipt.Applied, err)
	}
	r.confirmRegistrations(t)
}

// workstateReport is the succeeded report of an execution request; the optional text is its result.
func workstateReport(exec string, result ...string) workstate.ExecutionReport {
	rep := workstate.ExecutionReport{ExecutionRequestID: exec, Status: workstate.ExecutionSucceeded}
	if len(result) > 0 {
		rep.Result = result[0]
	}
	return rep
}

// stepClock is a clock the test moves.
type stepClock struct{ now time.Time }

// Now returns the time the test set.
func (c *stepClock) Now() time.Time { return c.now }

// attemptOf returns the attempt of the execution request.
func (r *rig) attemptOf(t *testing.T, exec string) work.Attempt {
	t.Helper()
	for _, a := range r.st.states[testWorkID].Attempts {
		if a.ExecutionRequestID == exec {
			return a
		}
	}
	t.Fatalf("no attempt for %q", exec)
	return work.Attempt{}
}

// startDev opens item-1 for dev, starts its attempt and returns the execution request.
func (r *rig) startDev(t *testing.T) string {
	t.Helper()
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.run(t)
	return r.execOf(t, "item-1")
}

// TestTurnMessagesAndTheActionAreOneReceipt: a submit with a note and a request is one report with one receipt; both
// messages are kept, the request opens the inbox item of its recipient, and the item is submitted.
func TestTurnMessagesAndTheActionAreOneReceipt(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, true)
	exec := r.startDev(t)
	if snap, _ := r.st.states[testWorkID].AttemptSnapshot(exec); snap.SchemaKind != work.SchemaKindV2 || !snap.Schema {
		t.Fatalf("the attempt of a coop work has the schema kind %q (schema %v), want v2", snap.SchemaKind, snap.Schema)
	}
	out, err := r.report(t, exec, action(t, workbridgev1.Action{
		Action: workbridgev1.ActionSubmit, Text: "done",
		Messages: []workbridgev1.Message{
			{To: "lead", Kind: workbridgev1.MessageNote, Text: "fyi: the cache is cold"},
			{To: "rev", Kind: workbridgev1.MessageRequest, Text: "please look at the diff"},
		},
	}))
	if err != nil || !out.Recorded || !out.Receipt.Applied {
		t.Fatalf("report: recorded=%v applied=%v err=%v", out.Recorded, out.Receipt.Applied, err)
	}
	st := r.st.states[testWorkID]
	ref := reportRef(workstateReport(exec))
	if len(st.PeerMessages) != 2 || st.PeerMessages[0].ID != workids.Derived("pm-", ref+"#0") || st.PeerMessages[1].ID != workids.Derived("pm-", ref+"#1") {
		t.Fatalf("messages = %+v, want two with ids derived from the report", st.PeerMessages)
	}
	if m := st.PeerMessages[1]; m.From != "dev" || m.To != "rev" || m.Kind != work.PeerRequest || m.ItemID != "item-1" {
		t.Fatalf("the request = %+v", m)
	}
	inbox := itemsWhere(st, func(it work.Item) bool { return it.Kind == work.ItemKindInbox })
	if len(inbox) != 1 || inbox[0].AssigneeID != "rev" || inbox[0].State != work.ItemReady || inbox[0].ID != workids.Derived("inbox-", ref+"#1") {
		t.Fatalf("inbox items = %+v, want one ready for rev", inbox)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemSubmitted {
		t.Fatalf("item-1 is %s, want submitted in the same step", it.State)
	}
	// One receipt holds the messages and the action: the events of the receipt run from the first message to the submit.
	rec := r.st.receipts[receiptKey(testWorkID, ref)]
	if !rec.Applied || rec.LastSeq-rec.FirstSeq < 3 {
		t.Fatalf("receipt = %+v, want one applied receipt over the messages, the inbox and the submit", rec)
	}
}

// TestRepeatedReportDoesNotDuplicateTheMessages: the same report again is a receipt replay and keeps each message once.
func TestRepeatedReportDoesNotDuplicateTheMessages(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, true)
	exec := r.startDev(t)
	output := action(t, workbridgev1.Action{
		Action: workbridgev1.ActionSubmit, Text: "done",
		Messages: []workbridgev1.Message{{To: "lead", Kind: workbridgev1.MessageNote, Text: "fyi"}},
	})
	if _, err := r.report(t, exec, output); err != nil {
		t.Fatal(err)
	}
	again, err := r.report(t, exec, output)
	if err != nil || !again.Receipt.Replayed {
		t.Fatalf("repeat: replayed=%v err=%v", again.Receipt.Replayed, err)
	}
	if n := len(r.st.states[testWorkID].PeerMessages); n != 1 {
		t.Fatalf("%d messages after a repeated report, want 1", n)
	}
}

// TestForeignFieldsOfAContinueAreDropped: a strict run fills every property, so the fields of other kinds are prose; the
// action decides, and none of them reaches the domain.
func TestForeignFieldsOfAContinueAreDropped(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, true)
	exec := r.startDev(t)
	out, err := r.report(t, exec, action(t, workbridgev1.Action{
		Action: workbridgev1.ActionContinue, Text: "more later", Question: "why?", AddressedTo: "rev", Verdict: "approved", Remarks: "none",
		Parts:      []workbridgev1.DelegatedPart{{Goal: "x", AssigneeID: "rev"}},
		HandoverTo: "rev", Evidence: []string{"e"}, Condition: "never", QuestionID: "q", RequestMessageID: "m",
	}))
	if err != nil || !out.Receipt.Applied {
		t.Fatalf("report: applied=%v err=%v", out.Receipt.Applied, err)
	}
	st := r.st.states[testWorkID]
	it := r.item(t, "item-1")
	if it.State != work.ItemReady || it.Continues != 1 || it.Attempts != 0 || it.FailureReason != "" {
		t.Fatalf("item = %s continues=%d attempts=%d reason=%q, want ready, 1, 0, none", it.State, it.Continues, it.Attempts, it.FailureReason)
	}
	if len(st.Questions) != 0 || len(st.PeerMessages) != 0 || len(st.Items) != 1 || it.HandoverTo != "" {
		t.Fatalf("a foreign field reached the domain: questions %d, messages %d, items %d, handover %q", len(st.Questions), len(st.PeerMessages), len(st.Items), it.HandoverTo)
	}
	if got := r.attemptOf(t, exec).Outcome; got != work.OutcomeContinued {
		t.Fatalf("attempt outcome = %q, want continued", got)
	}
}

// TestAMessageToAStrangerFailsTheWholeOutput: one bad message makes the output an invalid action. Nothing is kept, not
// even the valid message before it, and the action is not applied.
func TestAMessageToAStrangerFailsTheWholeOutput(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, true)
	exec := r.startDev(t)
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{
		Action: workbridgev1.ActionSubmit, Text: "done",
		Messages: []workbridgev1.Message{
			{To: "rev", Kind: workbridgev1.MessageNote, Text: "fine"},
			{To: "ghost", Kind: workbridgev1.MessageNote, Text: "who?"},
		},
	})); err != nil {
		t.Fatal(err)
	}
	it := r.item(t, "item-1")
	if it.State != work.ItemReady || it.FailureReason != work.ReasonInvalidActionOutput {
		t.Fatalf("item = %s/%q, want ready after an invalid action output", it.State, it.FailureReason)
	}
	if st := r.st.states[testWorkID]; len(st.PeerMessages) != 0 || r.attemptOf(t, exec).Result != nil {
		t.Fatalf("a partial turn was kept: %d messages", len(st.PeerMessages))
	}
}

// TestSchemaV1RunHasNeitherMessagesNorTheNewActions: a work whose Core did not announce cooperation sends schema v1, and
// what the new schema adds is an invalid action there, because the journal it would write is one an older Core cannot read.
func TestSchemaV1RunHasNeitherMessagesNorTheNewActions(t *testing.T) {
	outputs := map[string]string{
		"messages":       action(t, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "x", Messages: []workbridgev1.Message{{To: "rev", Kind: workbridgev1.MessageNote, Text: "n"}}}),
		"continue":       action(t, workbridgev1.Action{Action: workbridgev1.ActionContinue}),
		"wait":           action(t, workbridgev1.Action{Action: workbridgev1.ActionWait, Condition: "c"}),
		"answer":         action(t, workbridgev1.Action{Action: workbridgev1.ActionAnswer, QuestionID: "q", Text: "a"}),
		"accept request": action(t, workbridgev1.Action{Action: workbridgev1.ActionAcceptRequest, RequestMessageID: "m"}),
	}
	for name, output := range outputs {
		t.Run(name, func(t *testing.T) {
			r := newRig()
			r.registerCoopWork(t, false)
			exec := r.startDev(t)
			if snap, _ := r.st.states[testWorkID].AttemptSnapshot(exec); snap.SchemaKind != "" {
				t.Fatalf("a work without cooperation has the schema kind %q, want none", snap.SchemaKind)
			}
			if _, err := r.report(t, exec, output); err != nil {
				t.Fatal(err)
			}
			if it := r.item(t, "item-1"); it.FailureReason != work.ReasonInvalidActionOutput || it.State != work.ItemReady {
				t.Fatalf("item = %s/%q, want an invalid action output", it.State, it.FailureReason)
			}
		})
	}
}

// TestAskGoesToTheParticipantInSchemaV2Only: in schema v2 a question to a participant is internal and opens the inbox
// item of the addressee; a run of schema v1 asks the person, as before cooperation.
func TestAskGoesToTheParticipantInSchemaV2Only(t *testing.T) {
	ask := func(t *testing.T, coop bool) work.State {
		r := newRig()
		r.registerCoopWork(t, coop)
		exec := r.startDev(t)
		if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "which database?", AddressedTo: "rev"})); err != nil {
			t.Fatal(err)
		}
		return r.st.states[testWorkID]
	}
	v2 := ask(t, true)
	if len(v2.Questions) != 1 || v2.Questions[0].AddressedTo != "rev" || v2.Questions[0].Seq == 0 {
		t.Fatalf("v2 question = %+v, want one addressed to rev", v2.Questions)
	}
	if inbox := itemsWhere(v2, func(it work.Item) bool { return it.Kind == work.ItemKindInbox && it.AssigneeID == "rev" }); len(inbox) != 1 {
		t.Fatalf("inbox items of rev = %d, want 1", len(inbox))
	}
	v1 := ask(t, false)
	if len(v1.Questions) != 1 || v1.Questions[0].AddressedTo != "" {
		t.Fatalf("v1 question = %+v, want one for the person", v1.Questions)
	}
	if inbox := itemsWhere(v1, func(it work.Item) bool { return it.Kind == work.ItemKindInbox }); len(inbox) != 0 {
		t.Fatalf("a v1 question opened %d inbox items", len(inbox))
	}
}

// TestAnswerActionAnswersAnInternalQuestion: the addressee answers from its inbox item with the answer action; the item that
// asked is ready again, the answer is a message to its asker, and the attempt of the answer ends with a result.
func TestAnswerActionAnswersAnInternalQuestion(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, true)
	exec := r.startDev(t)
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "which database?", AddressedTo: "rev"})); err != nil {
		t.Fatal(err)
	}
	st := r.st.states[testWorkID]
	question := st.Questions[0]
	inbox := itemsWhere(st, func(it work.Item) bool { return it.Kind == work.ItemKindInbox })[0]
	r.run(t)
	revExec := r.execOf(t, inbox.ID)
	out, err := r.report(t, revExec, action(t, workbridgev1.Action{Action: workbridgev1.ActionAnswer, QuestionID: question.ID, Text: "postgres", Question: "stray"}))
	if err != nil || !out.Receipt.Applied {
		t.Fatalf("answer: applied=%v err=%v", out.Receipt.Applied, err)
	}
	st = r.st.states[testWorkID]
	if st.Questions[0].AnswerMessageID == "" {
		t.Fatal("the question is still open")
	}
	if it := r.item(t, "item-1"); it.State != work.ItemReady {
		t.Fatalf("the item that asked is %s, want ready", it.State)
	}
	if n := len(st.PeerMessages); n != 1 || st.PeerMessages[0].Kind != work.PeerAnswer || st.PeerMessages[0].To != "dev" || st.PeerMessages[0].Text != "postgres" {
		t.Fatalf("messages = %+v, want the one answer to dev", st.PeerMessages)
	}
	if got := r.attemptOf(t, revExec).Outcome; got != work.OutcomeSubmitted {
		t.Fatalf("the attempt of the answer ended as %q, want submitted", got)
	}
}

// TestAcceptRequestActionCreatesTheObligation: a request is delivered without an obligation; the recipient takes it with
// accept_request, which creates the task for the recipient with the request as its goal.
func TestAcceptRequestActionCreatesTheObligation(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, true)
	exec := r.startDev(t)
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{
		Action:   workbridgev1.ActionContinue,
		Messages: []workbridgev1.Message{{To: "rev", Kind: workbridgev1.MessageRequest, Text: "review the migration"}},
	})); err != nil {
		t.Fatal(err)
	}
	st := r.st.states[testWorkID]
	request := st.PeerMessages[0]
	if tasks := itemsWhere(st, func(it work.Item) bool { return it.RequestMessageID != "" }); len(tasks) != 0 {
		t.Fatalf("delivery of a request created an obligation: %+v", tasks)
	}
	inbox := itemsWhere(st, func(it work.Item) bool { return it.Kind == work.ItemKindInbox })[0]
	r.run(t)
	revExec := r.execOf(t, inbox.ID)
	if _, err := r.report(t, revExec, action(t, workbridgev1.Action{Action: workbridgev1.ActionAcceptRequest, RequestMessageID: request.ID})); err != nil {
		t.Fatal(err)
	}
	tasks := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.RequestMessageID == request.ID })
	if len(tasks) != 1 || tasks[0].AssigneeID != "rev" || tasks[0].Goal != "review the migration" || tasks[0].ParentID != "item-1" || tasks[0].Kind != "" {
		t.Fatalf("obligations = %+v, want one task for rev below item-1", tasks)
	}
}

// TestWaitActionHoldsItsTimeAndTheTickWakesIt: a wait needs the clock of the host. The item waits with its condition and a
// time to look again; the tick of the reconciliation does nothing before that time and makes the item ready after it.
func TestWaitActionHoldsItsTimeAndTheTickWakesIt(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, true)
	exec := r.startDev(t)
	clock := &stepClock{now: time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)}
	wait := action(t, workbridgev1.Action{Action: workbridgev1.ActionWait, Condition: "CI is green", ReconsiderAfterSeconds: 300})

	// Without a clock the wait has no time, so it is an invalid action and the attempt fails.
	noClock := NewRecordResult(r.st)
	if _, err := noClock.Execute(context.Background(), ResultRequest{WorkID: testWorkID, Report: workstateReport(exec, wait)}); err != nil {
		t.Fatal(err)
	}
	if it := r.item(t, "item-1"); it.FailureReason != work.ReasonInvalidActionOutput {
		t.Fatalf("a wait without a clock left the item %s/%q", it.State, it.FailureReason)
	}

	r.run(t)
	exec = r.execOf(t, "item-1")
	withClock := NewRecordResult(r.st).WithClock(clock)
	if _, err := withClock.Execute(context.Background(), ResultRequest{WorkID: testWorkID, Report: workstateReport(exec, wait)}); err != nil {
		t.Fatal(err)
	}
	it := r.item(t, "item-1")
	want := clock.now.UnixMilli() + 300_000
	if it.State != work.ItemWaiting || it.WaitReason != work.WaitCondition || it.Condition != "CI is green" || it.ReconsiderAtMs != want {
		t.Fatalf("item = %s/%s condition %q at %d, want waiting on the condition at %d", it.State, it.WaitReason, it.Condition, it.ReconsiderAtMs, want)
	}

	tick := NewTick(r.st, r.ids, clock)
	applies := r.st.applies
	clock.now = clock.now.Add(299 * time.Second)
	if res, err := tick.Execute(context.Background(), testWorkID); err != nil || res.Receipt.Applied {
		t.Fatalf("an early tick: applied=%v err=%v", res.Receipt.Applied, err)
	}
	if r.st.applies != applies {
		t.Fatal("a tick with no wait due wrote a command")
	}
	clock.now = clock.now.Add(2 * time.Second)
	res, err := tick.Execute(context.Background(), testWorkID)
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("the due tick: applied=%v err=%v", res.Receipt.Applied, err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemReady || it.Condition != "" || it.ReconsiderAtMs != 0 {
		t.Fatalf("after the tick item = %s condition %q at %d, want ready", it.State, it.Condition, it.ReconsiderAtMs)
	}
}

// TestTickNeedsAClock: a tick without a clock is refused before the store.
func TestTickNeedsAClock(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, true)
	if _, err := NewTick(r.st, r.ids, nil).Execute(context.Background(), testWorkID); err == nil {
		t.Fatal("a tick without a clock ran")
	}
	if _, err := NewTick(r.st, r.ids, &stepClock{}).Execute(context.Background(), ""); !errors.Is(err, work.ErrInvalid) {
		t.Fatalf("a tick without a work id: %v", err)
	}
}

// TestScheduleStampsTheAttemptOfACoopWorkOnly: the time of the host reaches the attempts of a work whose Core announced
// cooperation; a work without it keeps the command free of time, so its journal encodes as before.
func TestScheduleStampsTheAttemptOfACoopWorkOnly(t *testing.T) {
	clock := &stepClock{now: time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)}
	for _, coop := range []bool{true, false} {
		r := newRig()
		r.sched.WithClock(clock)
		r.registerCoopWork(t, coop)
		exec := r.startDev(t)
		got := r.attemptOf(t, exec).StartedAtMs
		if coop && got != clock.now.UnixMilli() {
			t.Fatalf("coop work: StartedAtMs = %d, want %d", got, clock.now.UnixMilli())
		}
		if !coop && got != 0 {
			t.Fatalf("work without cooperation: StartedAtMs = %d, want 0", got)
		}
	}
}

// TestAskCommandKeepsItsFingerprintAndOpensTheInbox: the new fields of an ask are not part of the fingerprint when empty,
// so an ask stored before still replays, and a question to a participant opens its inbox item with an id derived from the
// command reference.
func TestAskCommandKeepsItsFingerprintAndOpensTheInbox(t *testing.T) {
	type oldAsk struct {
		CommandRef         string
		Origin             threadcore.Origin
		ExecutionRequestID string
		QuestionID         string
		Text               string
	}
	old := mustFingerprint(t, "Ask", oldAsk{CommandRef: "c", Origin: threadcore.OriginAgent, ExecutionRequestID: "e", QuestionID: "q", Text: "t"})
	p, err := prepareOp(work.AskInput{ExecutionRequestID: "e", QuestionID: "q", Text: "t"}, "c", "dev", threadcore.OriginAgent)
	if err != nil || p.fingerprint != old {
		t.Fatalf("the fingerprint of an ask changed: %v", err)
	}

	r := newRig()
	r.registerCoopWork(t, true)
	exec := r.startDev(t)
	res, err := r.command(t, "ask-1", "dev", threadcore.OriginAgent, work.AskInput{ExecutionRequestID: exec, QuestionID: "q-1", Text: "which?", AddressedTo: "rev"})
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("ask: applied=%v err=%v", res.Receipt.Applied, err)
	}
	inbox := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.Kind == work.ItemKindInbox })
	if len(inbox) != 1 || inbox[0].ID != workids.Derived("inbox-", "ask-1") || inbox[0].AssigneeID != "rev" {
		t.Fatalf("inbox items = %+v", inbox)
	}
}

// TestWireBoundsEqualTheBoundsOfTheDomain: the domain cannot import the wire contract, so this test is where the two
// definitions of the message bounds meet.
func TestWireBoundsEqualTheBoundsOfTheDomain(t *testing.T) {
	if workbridgev1.MaxMessagesPerTurn != work.MaxMessagesPerTurn || workbridgev1.MaxMessageBytes != work.MaxMessageBytes {
		t.Fatalf("wire bounds %d/%d, domain bounds %d/%d", workbridgev1.MaxMessagesPerTurn, workbridgev1.MaxMessageBytes, work.MaxMessagesPerTurn, work.MaxMessageBytes)
	}
	if workbridgev1.SchemaV2 != work.SchemaKindV2 || workbridgev1.SchemaV1 != work.SchemaKindV1 {
		t.Fatal("the schema kinds of the wire and the domain differ")
	}
}

// TestCheckActionBoundsOfV2: the bounds of the new fields are checked before the domain, wherever they stand.
func TestCheckActionBoundsOfV2(t *testing.T) {
	long := strings.Repeat("a", workbridgev1.MaxMessageBytes+1)
	many := make([]workbridgev1.Message, workbridgev1.MaxMessagesPerTurn+1)
	for i := range many {
		many[i] = workbridgev1.Message{To: "rev", Kind: workbridgev1.MessageNote, Text: "n"}
	}
	cases := map[string]workbridgev1.Action{
		"too many messages":        {Action: workbridgev1.ActionContinue, Messages: many},
		"oversized message":        {Action: workbridgev1.ActionContinue, Messages: []workbridgev1.Message{{To: "rev", Kind: workbridgev1.MessageNote, Text: long}}},
		"unknown message kind":     {Action: workbridgev1.ActionContinue, Messages: []workbridgev1.Message{{To: "rev", Kind: "shout", Text: "n"}}},
		"oversized recipient":      {Action: workbridgev1.ActionContinue, Messages: []workbridgev1.Message{{To: strings.Repeat("r", 200), Kind: workbridgev1.MessageNote, Text: "n"}}},
		"wait without a condition": {Action: workbridgev1.ActionWait},
		"oversized condition":      {Action: workbridgev1.ActionWait, Condition: strings.Repeat("c", work.MaxConditionBytes+1)},
		"negative reconsideration": {Action: workbridgev1.ActionWait, Condition: "c", ReconsiderAfterSeconds: -1},
		"absurd reconsideration":   {Action: workbridgev1.ActionWait, Condition: "c", ReconsiderAfterSeconds: maxReconsiderSeconds + 1},
		"answer without question":  {Action: workbridgev1.ActionAnswer, Text: "a"},
		"answer without text":      {Action: workbridgev1.ActionAnswer, QuestionID: "q"},
		"accept without request":   {Action: workbridgev1.ActionAcceptRequest},
	}
	for name, a := range cases {
		if err := checkAction(a); !errors.Is(err, errActionOutput) {
			t.Errorf("%s: checkAction = %v, want an invalid action output", name, err)
		}
	}
	ok := workbridgev1.Action{Action: workbridgev1.ActionContinue, Messages: many[:workbridgev1.MaxMessagesPerTurn]}
	if err := checkAction(ok); err != nil {
		t.Errorf("the largest turn: %v", err)
	}
	kept := normalizeAction(workbridgev1.Action{
		Action: workbridgev1.ActionWait, Condition: "c", ReconsiderAfterSeconds: 90, Text: "t", Question: "q", Messages: many[:1],
	})
	if kept.Condition != "c" || kept.ReconsiderAfterSeconds != 90 || len(kept.Messages) != 1 || kept.Text != "" || kept.Question != "" {
		t.Errorf("normalized wait = %+v", kept)
	}
}

// TestACommandAskOfBeforeCooperationAsksThePerson (F1): the command path has the gate of the turn output. An ask that names
// a participant, sent for an attempt of schema v1, is a question for the person and opens no inbox item; for an attempt of
// schema v2 it is internal. The question of a person carries no sequence, so it encodes as before cooperation (M1).
func TestACommandAskOfBeforeCooperationAsksThePerson(t *testing.T) {
	for _, coop := range []bool{false, true} {
		r := newRig()
		r.registerCoopWork(t, coop)
		exec := r.startDev(t)
		res, err := r.command(t, "ask-1", "dev", threadcore.OriginAgent, work.AskInput{ExecutionRequestID: exec, QuestionID: "q-1", Text: "which?", AddressedTo: "rev"})
		if err != nil || !res.Receipt.Applied {
			t.Fatalf("coop=%v ask: applied=%v err=%v", coop, res.Receipt.Applied, err)
		}
		st := r.st.states[testWorkID]
		inbox := itemsWhere(st, func(it work.Item) bool { return it.Kind == work.ItemKindInbox })
		q := st.Questions[0]
		if coop {
			if q.AddressedTo != "rev" || q.Seq == 0 || len(inbox) != 1 {
				t.Fatalf("coop: question %+v, inbox %d, want an internal question with its inbox", q, len(inbox))
			}
			continue
		}
		if q.AddressedTo != "" || q.ToPerson || q.Seq != 0 || len(inbox) != 0 {
			t.Fatalf("before cooperation: question %+v, inbox %d, want a question for the person and no inbox", q, len(inbox))
		}
	}
}

// TestStringsCoreRefusesNeverBecomePartOfATurn (Assignment): a NUL in a message, a condition or an id passes JSON and UTF-8 but
// Core refuses an event that holds it and the projection of the work would stop. The whole output is an invalid action
// before anything is applied: no message, no wait.
func TestStringsCoreRefusesNeverBecomePartOfATurn(t *testing.T) {
	cases := map[string]workbridgev1.Action{
		"message text": {Action: workbridgev1.ActionSubmit, Text: "done", Messages: []workbridgev1.Message{
			{To: "lead", Kind: workbridgev1.MessageNote, Text: "fine"}, {To: "rev", Kind: workbridgev1.MessageNote, Text: "a\x00b"},
		}},
		"message recipient": {Action: workbridgev1.ActionSubmit, Text: "done", Messages: []workbridgev1.Message{{To: "re\x00v", Kind: workbridgev1.MessageNote, Text: "n"}}},
		"condition":         {Action: workbridgev1.ActionWait, Condition: "CI\x00green", ReconsiderAfterSeconds: 120},
		"result text":       {Action: workbridgev1.ActionSubmit, Text: "do\x00ne"},
		"question":          {Action: workbridgev1.ActionAsk, Question: "wh\x00y"},
	}
	for name, a := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig()
			r.registerCoopWork(t, true)
			exec := r.startDev(t)
			clock := &stepClock{now: time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)}
			if _, err := NewRecordResult(r.st).WithClock(clock).Execute(context.Background(), ResultRequest{WorkID: testWorkID, Report: workstateReport(exec, action(t, a))}); err != nil {
				t.Fatal(err)
			}
			st := r.st.states[testWorkID]
			it := r.item(t, "item-1")
			if it.FailureReason != work.ReasonInvalidActionOutput || len(st.PeerMessages) != 0 || it.Condition != "" || len(st.Questions) != 0 {
				t.Fatalf("item %s/%q, messages %d, questions %d: the output was applied in part", it.State, it.FailureReason, len(st.PeerMessages), len(st.Questions))
			}
		})
	}
}

// TestTickWakesPiledUpWaitsInBoundedCommands (F4): the waits that piled up are woken command by command, each command wakes
// at most work.MaxWakesPerTick, every command wakes some, and when none is due the pass writes nothing.
func TestTickWakesPiledUpWaitsInBoundedCommands(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, true)
	const waiting = 3*work.MaxWakesPerTick + 5
	st := r.st.states[testWorkID]
	for i := range waiting {
		st.Items = append(st.Items, work.Item{
			ID: "w-" + strconv.Itoa(i), WorkID: testWorkID, AuthorID: "owner",
			LeadID: "dev", AssigneeID: "dev", Goal: "g", State: work.ItemWaiting, WaitReason: work.WaitCondition, Condition: "c",
			ReconsiderAtMs: 1_000, Revision: 1, Role: "executor",
		})
	}
	r.st.states[testWorkID] = st
	clock := &stepClock{now: time.UnixMilli(5_000)}
	before := r.st.applies
	if _, err := NewTick(r.st, r.ids, clock).Execute(context.Background(), testWorkID); err != nil {
		t.Fatal(err)
	}
	if got := r.st.applies - before; got != 4 {
		t.Fatalf("%d commands woke %d waits, want 4", got, waiting)
	}
	for _, it := range r.st.states[testWorkID].Items {
		if it.WaitReason == work.WaitCondition {
			t.Fatalf("item %q still waits", it.ID)
		}
	}
	before = r.st.applies
	if _, err := NewTick(r.st, r.ids, clock).Execute(context.Background(), testWorkID); err != nil || r.st.applies != before {
		t.Fatalf("a pass with nothing due wrote %d commands (%v)", r.st.applies-before, err)
	}
	for _, rec := range r.st.receipts {
		if rec.Applied && rec.FirstSeq > 0 && rec.LastSeq-rec.FirstSeq >= work.MaxWakesPerTick && strings.Contains(rec.CommandID, "id-") {
			t.Fatalf("receipt %s holds %d events, more than %d", rec.CommandID, rec.LastSeq-rec.FirstSeq+1, work.MaxWakesPerTick)
		}
	}
}
