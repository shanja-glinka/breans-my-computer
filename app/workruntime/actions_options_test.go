package workruntime

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// A question for the person may offer answers to pick with a button (D-131): they are kept with the question, in order, and a
// question without them has none.
func TestAskForThePersonOffersAnswers(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.run(t)
	offer := []workbridgev1.ActionOption{{Label: "Postgres", Value: "Use Postgres."}, {Label: "SQLite", Value: "Use SQLite, we have one user."}}
	if _, err := r.report(t, r.execOf(t, "item-1"), action(t, workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "which database?", Options: offer})); err != nil {
		t.Fatal(err)
	}
	qs := r.st.states[testWorkID].Questions
	if len(qs) != 1 || len(qs[0].Options) != 2 || qs[0].Options[0] != (work.QuestionOption{Label: "Postgres", Value: "Use Postgres."}) || qs[0].Options[1].Label != "SQLite" {
		t.Fatalf("questions %+v", qs)
	}

	r.send(t, "c2", "item-2", "dev", "and the cache")
	r.run(t)
	if _, err := r.report(t, r.execOf(t, "item-2"), action(t, workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "which cache?"})); err != nil {
		t.Fatal(err)
	}
	if qs := r.st.states[testWorkID].Questions; len(qs) != 2 || len(qs[1].Options) != 0 {
		t.Fatalf("a question without offers has none: %+v", qs)
	}
}

// Offers outside their bounds, repeated or padded labels, and offers with a question for a participant are refused as an invalid
// action: no question is stored. Options on another kind of action are dropped with the other foreign fields.
func TestAnAskWithBadOffersIsAnInvalidAction(t *testing.T) {
	long := strings.Repeat("a", work.MaxOptionLabelRunes+1)
	nine := make([]workbridgev1.ActionOption, work.MaxQuestionOptions+1)
	for i := range nine {
		nine[i] = workbridgev1.ActionOption{Label: strings.Repeat("x", i+1), Value: "v"}
	}
	for name, options := range map[string][]workbridgev1.ActionOption{
		"nine":         nine,
		"long label":   {{Label: long, Value: "v"}},
		"long value":   {{Label: "a", Value: strings.Repeat("v", work.MaxOptionValueBytes+1)}},
		"not text":     {{Label: "a\x00b", Value: "v"}},
		"blank label":  {{Label: "", Value: "v"}},
		"padded label": {{Label: " a", Value: "v"}},
		"two lines":    {{Label: "a\nb", Value: "v"}},
		"same label":   {{Label: "a", Value: "1"}, {Label: "a", Value: "2"}},
		"blank value":  {{Label: "a", Value: " "}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig()
			r.registerCoopWork(t, true)
			exec := r.startDev(t)
			clock := &stepClock{now: time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)}
			a := workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "which?", Options: options}
			if _, err := NewRecordResult(r.st).WithClock(clock).Execute(context.Background(), ResultRequest{WorkID: testWorkID, Report: workstateReport(exec, action(t, a))}); err != nil {
				t.Fatal(err)
			}
			st := r.st.states[testWorkID]
			if it := r.item(t, "item-1"); len(st.Questions) != 0 || it.FailureReason != work.ReasonInvalidActionOutput {
				t.Fatalf("a bad offer was kept: reason %q, questions %d", it.FailureReason, len(st.Questions))
			}
		})
	}

	t.Run("a question for a participant", func(t *testing.T) {
		r := newRig()
		r.registerCoopWork(t, true)
		exec := r.startDev(t)
		clock := &stepClock{now: time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)}
		a := workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "which?", AddressedTo: "rev", Options: []workbridgev1.ActionOption{{Label: "a", Value: "b"}}}
		if _, err := NewRecordResult(r.st).WithClock(clock).Execute(context.Background(), ResultRequest{WorkID: testWorkID, Report: workstateReport(exec, action(t, a))}); err != nil {
			t.Fatal(err)
		}
		if st := r.st.states[testWorkID]; len(st.Questions) != 0 {
			t.Fatalf("offers to a participant were kept: %+v", st.Questions)
		}
	})
}

// A question has one answer (D-131 item 4): the answer of the owner with the value of an offered button decides it, and a second
// answer to the same question is not taken as an answer: the core keeps it as an unclear message and the question keeps its first
// answer and its place.
func TestASecondAnswerToAnOfferedQuestionIsNotTaken(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.run(t)
	offer := []workbridgev1.ActionOption{{Label: "Postgres", Value: "Use Postgres."}, {Label: "SQLite", Value: "Use SQLite."}}
	if _, err := r.report(t, r.execOf(t, "item-1"), action(t, workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "which database?", Options: offer})); err != nil {
		t.Fatal(err)
	}
	q := r.st.states[testWorkID].Questions[0]
	answer := func(cmd, text string) work.Message {
		t.Helper()
		in := work.AcceptMessageInput{MessageID: "msg-" + cmd, AuthorID: "human", Text: text, ReplyToQuestionID: q.ID}
		if res, err := r.command(t, cmd, "human", threadcore.OriginHuman, in); err != nil || !res.Receipt.Applied {
			t.Fatalf("answer %s: applied=%v err=%v", cmd, res.Receipt.Applied, err)
		}
		msgs := r.st.states[testWorkID].Messages
		return msgs[len(msgs)-1]
	}
	first := answer("a1", offer[1].Value)
	if got := r.st.states[testWorkID].Questions[0].AnswerMessageID; got != first.ID || first.NeedsClarification {
		t.Fatalf("the answer by a button: question answered by %q, message %+v", got, first)
	}
	second := answer("a2", offer[0].Value)
	if got := r.st.states[testWorkID].Questions[0].AnswerMessageID; got != first.ID || !second.NeedsClarification {
		t.Fatalf("the second answer: question answered by %q, second message %+v", got, second)
	}
}
