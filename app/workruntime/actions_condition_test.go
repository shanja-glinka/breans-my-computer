package workruntime

import (
	"errors"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Tests of the condition message of a turn (IMPL-067 10C, W06). The representative of coopWork is "lead"; its first task
// item-1 is the root assignment, and the second message of the person, msg-c2, is the text the condition cites.

// leadWithAMessage opens item-1 and item-2 for the representative and starts item-1, returning its execution request.
func (r *rig) leadWithAMessage(t *testing.T) string {
	t.Helper()
	r.send(t, "c1", "item-1", "lead", "build the report")
	r.send(t, "c2", "item-2", "lead", "use PostgreSQL, never MySQL")
	r.run(t)
	return r.execOf(t, "item-1")
}

// leadStart is leadWithAMessage as a start function of a table.
func leadStart(t *testing.T, r *rig) string { return r.leadWithAMessage(t) }

func conditionAction(root, message, interpretation string) string {
	return `{"action":"submit","text":"done","messages":[{"to":"` + root + `","kind":"condition","text":"` + interpretation + `","replyTo":"` + message + `"}]}`
}

// TestTheRepresentativeRecordsAConditionWithItsTurn: the condition is bound to the root named in "to", cites the message in
// "replyTo", is derived from the report so a replay keeps it once, and is one receipt with the action; the result of the
// attempt that recorded it is not stale.
func TestTheRepresentativeRecordsAConditionWithItsTurn(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, true)
	exec := r.leadWithAMessage(t)
	out, err := r.report(t, exec, conditionAction("item-1", "msg-c2", "no MySQL"))
	if err != nil || !out.Recorded || !out.Receipt.Applied {
		t.Fatalf("report: recorded=%v applied=%v err=%v", out.Recorded, out.Receipt.Applied, err)
	}
	st := r.st.states[testWorkID]
	ref := reportRef(workstateReport(exec))
	if len(st.Conditions) != 1 {
		t.Fatalf("conditions = %+v, want one", st.Conditions)
	}
	c := st.Conditions[0]
	if c.ID != workids.Derived("cond-", ref+"#0") || c.RootItemID != "item-1" || c.MessageID != "msg-c2" || c.AuthorID != "lead" ||
		c.Interpretation != "no MySQL" || c.ExecutionRequestID != exec {
		t.Fatalf("condition = %+v", c)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemSubmitted {
		t.Fatalf("item-1 is %s, want submitted with the condition in the same step", it.State)
	}
	if r.attemptOf(t, exec).StaleConditions {
		t.Fatal("the attempt that recorded the condition has a stale result")
	}
	if len(st.PeerMessages) != 0 {
		t.Fatalf("a condition became a message between participants: %+v", st.PeerMessages)
	}

	// The same report again is a replay: the condition stays one.
	again, err := r.report(t, exec, conditionAction("item-1", "msg-c2", "no MySQL"))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.st.states[testWorkID].Conditions) != 1 {
		t.Fatalf("a repeated report (%+v) left %d conditions", again, len(r.st.states[testWorkID].Conditions))
	}
}

// TestAConditionOfAnotherSenderFailsTheWholeOutput: only the representative records a condition, a root that is no root,
// an unknown message and a message of a colleague are refused, and each refusal makes the output an invalid action: the
// action is not applied and nothing of the turn is kept.
func TestAConditionOfAnotherSenderFailsTheWholeOutput(t *testing.T) {
	cases := map[string]struct {
		output string
		start  func(t *testing.T, r *rig) string
	}{
		"a member that is not the representative": {
			output: conditionAction("item-1", "msg-c2", "x"),
			start: func(t *testing.T, r *rig) string {
				r.send(t, "c1", "item-1", "dev", "build the report")
				r.send(t, "c2", "item-2", "dev", "use PostgreSQL")
				r.run(t)
				return r.execOf(t, "item-1")
			},
		},
		"a question id":      {output: `{"action":"submit","text":"done","messages":[{"to":"item-1","kind":"condition","text":"x","replyTo":"msg-c2","questionId":"q-1"}]}`, start: leadStart},
		"an unknown message": {output: conditionAction("item-1", "msg-none", "x"), start: leadStart},
		"an unknown root":    {output: conditionAction("item-none", "msg-c2", "x"), start: leadStart},
		"no message":         {output: conditionAction("item-1", "", "x"), start: leadStart},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig()
			r.registerCoopWork(t, true)
			exec := c.start(t, r)
			if _, err := r.report(t, exec, c.output); err != nil {
				t.Fatal(err)
			}
			it := r.item(t, "item-1")
			if it.State != work.ItemReady || it.FailureReason != work.ReasonInvalidActionOutput {
				t.Fatalf("item = %s/%q, want an invalid action output", it.State, it.FailureReason)
			}
			if st := r.st.states[testWorkID]; len(st.Conditions) != 0 || r.attemptOf(t, exec).Result != nil {
				t.Fatalf("a refused turn kept %d conditions", len(st.Conditions))
			}
		})
	}
}

// TestAConditionIsInvalidInSchemaV1: a work whose Core did not announce cooperation sends schema v1, which has no messages.
func TestAConditionIsInvalidInSchemaV1(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, false)
	exec := r.leadWithAMessage(t)
	if _, err := r.report(t, exec, conditionAction("item-1", "msg-c2", "x")); err != nil {
		t.Fatal(err)
	}
	if it := r.item(t, "item-1"); it.FailureReason != work.ReasonInvalidActionOutput {
		t.Fatalf("item = %s/%q, want an invalid action output", it.State, it.FailureReason)
	}
	if len(r.st.states[testWorkID].Conditions) != 0 {
		t.Fatal("a condition was kept in a work without cooperation")
	}
}

// TestConditionMessageBounds: the wire bounds of a message hold for a condition too, and the kind is known to the checks.
func TestConditionMessageBounds(t *testing.T) {
	ok := workbridgev1.Message{To: "item-1", Kind: workbridgev1.MessageCondition, Text: "t", ReplyTo: "msg"}
	if err := checkMessages([]workbridgev1.Message{ok}); err != nil {
		t.Fatalf("a condition message is refused: %v", err)
	}
	long := ok
	long.Text = strings.Repeat("я", workbridgev1.MaxMessageBytes)
	if err := checkMessages([]workbridgev1.Message{long}); err == nil {
		t.Fatal("a condition longer than a message is accepted")
	}
	if err := allowedBySchema(work.SchemaKindV2, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Messages: []workbridgev1.Message{ok}}); err != nil {
		t.Fatalf("schema v2 refuses a condition: %v", err)
	}
}

// TestTheOwnerRecordsAConditionByCommand (M5): the command binds the actor, derives the id of the condition from the
// command id, applies once under the same id, and refuses an actor that is neither the owner nor the representative.
func TestTheOwnerRecordsAConditionByCommand(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, true)
	r.send(t, "c1", "item-1", "lead", "build the report")
	r.send(t, "c2", "item-2", "lead", "use PostgreSQL, never MySQL")
	in := work.RecordConditionInput{RootItemID: "item-1", MessageID: "msg-c2", Interpretation: "no MySQL"}
	res, err := r.command(t, "cond-1", "owner", threadcore.OriginHuman, in)
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("condition: applied=%v err=%v", res.Receipt.Applied, err)
	}
	conds := r.st.states[testWorkID].Conditions
	if len(conds) != 1 || !strings.HasPrefix(conds[0].ID, "cond-") {
		t.Fatalf("conditions = %+v, want one with an id derived from the command", conds)
	}
	if conds[0].AuthorID != "owner" || conds[0].RootItemID != "item-1" || conds[0].ExecutionRequestID != "" {
		t.Fatalf("condition = %+v", conds[0])
	}
	again, err := r.command(t, "cond-1", "owner", threadcore.OriginHuman, in)
	if err != nil || !again.Receipt.Replayed || len(r.st.states[testWorkID].Conditions) != 1 {
		t.Fatalf("a repeat: replayed=%v err=%v conditions=%d", again.Receipt.Replayed, err, len(r.st.states[testWorkID].Conditions))
	}
	if _, err := r.command(t, "cond-2", "dev", threadcore.OriginHuman, in); !errors.Is(err, work.ErrForbidden) {
		t.Fatalf("a member that is no representative: %v, want forbidden", err)
	}
	named := in
	named.ActorID = "lead"
	if _, err := r.command(t, "cond-3", "owner", threadcore.OriginHuman, named); !errors.Is(err, work.ErrForbidden) {
		t.Fatalf("an actor named by the payload other than the sender: %v, want forbidden", err)
	}
	if len(r.st.states[testWorkID].Conditions) != 1 {
		t.Fatal("a refused command recorded a condition")
	}
}

// TestTheOwnerCommandChecksTheCooperationOfTheWork (F9) and the text of the interpretation (F7): in a work whose Core did
// not announce the protocol, and for an interpretation that is not text, the command is refused and the state is unchanged.
func TestTheOwnerCommandChecksTheCooperationOfTheWork(t *testing.T) {
	in := work.RecordConditionInput{RootItemID: "item-1", MessageID: "msg-c2", Interpretation: "no MySQL"}
	for name, c := range map[string]struct {
		coop bool
		in   work.RecordConditionInput
		want error
	}{
		"a work without cooperation":  {false, in, work.ErrForbidden},
		"a NUL in the interpretation": {true, work.RecordConditionInput{RootItemID: "item-1", MessageID: "msg-c2", Interpretation: "a\x00b"}, work.ErrInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig()
			r.registerCoopWork(t, c.coop)
			r.send(t, "c1", "item-1", "lead", "build the report")
			r.send(t, "c2", "item-2", "lead", "use PostgreSQL, never MySQL")
			before := r.st.states[testWorkID]
			if _, err := r.command(t, "cond-1", "owner", threadcore.OriginHuman, c.in); !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			after := r.st.states[testWorkID]
			if len(after.Conditions) != 0 || after.NextSeq != before.NextSeq {
				t.Fatalf("a refused command changed the state: %d conditions, seq %d -> %d", len(after.Conditions), before.NextSeq, after.NextSeq)
			}
		})
	}
}
