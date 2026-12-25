package workruntime

import (
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// journalRig is a cooperator rig whose attempt was frozen with coop3 in a work whose Core announced the journal (IMPL-071, D-147).
func journalRig(t *testing.T, kind string) (r *rig, item string) { //nolint:nonamedreturns // two results of different meaning
	t.Helper()
	r, exec := cooperatorRig(t)
	r.results.WithClock(&stepClock{now: time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)})
	st := r.st.states[testWorkID]
	st.Work.Decisions = true
	for i := range st.Attempts {
		if st.Attempts[i].ExecutionRequestID == exec {
			st.Attempts[i].Snapshot.SchemaKind = kind
		}
	}
	r.st.states[testWorkID] = st
	return r, exec
}

// TestTheJournalActionsAreOnlyInCoop3 (IMPL-071, D-147): every kind before coop3 refuses note_decision and revise_decisions, coop3 takes both, and
// coop3 keeps every action coop2 has.
func TestTheJournalActionsAreOnlyInCoop3(t *testing.T) {
	for _, name := range []string{workbridgev1.ActionNoteDecision, workbridgev1.ActionReviseDecisions} {
		for _, kind := range []string{"", work.SchemaKindV1, work.SchemaKindV2, work.SchemaKindCoop1, work.SchemaKindCoop2, work.SchemaKindAmbient1} {
			if err := allowedBySchema(kind, workbridgev1.Action{Action: name}); err == nil {
				t.Errorf("schema %q takes %s", kind, name)
			}
		}
		if err := allowedBySchema(work.SchemaKindCoop3, workbridgev1.Action{Action: name}); err != nil {
			t.Errorf("coop3 refuses %s: %v", name, err)
		}
	}
	two, _ := schemaRulesFor(work.SchemaKindCoop2)
	three, ok := schemaRulesFor(work.SchemaKindCoop3)
	if !ok || !three.messages {
		t.Fatal("coop3 is not a schema with messages")
	}
	for a := range two.actions {
		if !three.actions[a] {
			t.Errorf("coop3 lacks %s of coop2", a)
		}
	}
	if len(three.actions) != len(two.actions)+2 {
		t.Errorf("coop3 has %d actions, coop2 %d", len(three.actions), len(two.actions))
	}
}

// TestParseActionChecksTheFieldsOfTheJournal: the bounds of the fields of both actions, and what the normal form keeps of each.
func TestParseActionChecksTheFieldsOfTheJournal(t *testing.T) {
	bad := map[string]workbridgev1.Action{
		"a note without text":       {Action: workbridgev1.ActionNoteDecision},
		"a revision of nothing":     {Action: workbridgev1.ActionReviseDecisions},
		"a source with a NUL":       {Action: workbridgev1.ActionNoteDecision, Text: "x", Source: "m\x00"},
		"a source too long":         {Action: workbridgev1.ActionNoteDecision, Text: "x", Source: string(make([]byte, work.MaxDecisionSourceBytes+1))},
		"an empty id to remove":     {Action: workbridgev1.ActionReviseDecisions, Remove: []string{""}},
		"an entry that is not text": {Action: workbridgev1.ActionReviseDecisions, Add: []workbridgev1.ActionDecision{{Text: "a\x00"}}},
		"too many ids to remove":    {Action: workbridgev1.ActionReviseDecisions, Remove: make([]string, workbridgev1.MaxActionDecisions+1)},
		"too many entries to add":   {Action: workbridgev1.ActionReviseDecisions, Add: make([]workbridgev1.ActionDecision, workbridgev1.MaxActionDecisions+1)},
	}
	for name, a := range bad {
		if _, err := parseAction(action(t, a)); err == nil {
			t.Errorf("%s is a valid action", name)
		}
	}
	got, err := parseAction(action(t, workbridgev1.Action{
		Action: workbridgev1.ActionReviseDecisions, Remove: []string{"d1"}, Add: []workbridgev1.ActionDecision{{Text: "x", Source: "m-1"}}, Text: "stray", Source: "stray",
	}))
	if err != nil || got.Text != "" || got.Source != "" || len(got.Remove) != 1 || len(got.Add) != 1 || got.Add[0].Source != "m-1" {
		t.Fatalf("revise_decisions normalized to %+v, %v", got, err)
	}
	got, err = parseAction(action(t, workbridgev1.Action{Action: workbridgev1.ActionNoteDecision, Text: "x", Source: "m-1", Remove: []string{"d1"}}))
	if err != nil || got.Text != "x" || got.Source != "m-1" || len(got.Remove) != 0 {
		t.Fatalf("note_decision normalized to %+v, %v", got, err)
	}
}

// TestACoop3TurnWritesTheJournalAndStaysReady (IMPL-071, D-147): note_decision and revise_decisions change the journal and end the turn as a continue,
// so the cooperator takes its next turn on the journal it wrote; a repeat and an unknown id end the turn as an invalid output with the code.
func TestACoop3TurnWritesTheJournalAndStaysReady(t *testing.T) {
	r, exec := journalRig(t, work.SchemaKindCoop3)
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionNoteDecision, Text: "No third-party libraries."})); err != nil {
		t.Fatal(err)
	}
	st := r.st.states[testWorkID]
	if got := st.ActiveDecisions(); len(got) != 1 || got[0].ID != "d1" || got[0].Text != "No third-party libraries." || got[0].AtMs == 0 {
		a := r.attemptOf(t, exec)
		t.Fatalf("decisions = %+v; the turn ended %q: %q %q", st.Decisions, a.Outcome, a.FailureReason, a.RefusalCode)
	}
	if att := r.attemptOf(t, exec); att.Outcome != work.OutcomeContinued {
		t.Fatalf("the turn ended as %q, want continued", att.Outcome)
	}

	r2, exec2 := journalRig(t, work.SchemaKindCoop3)
	if _, err := r2.report(t, exec2, action(t, workbridgev1.Action{Action: workbridgev1.ActionNoteDecision, Text: "Reports in Russian."})); err != nil {
		t.Fatal(err)
	}
	// The next turn of the same work: a repeat of the text is refused with its code and nothing changes.
	r3, exec3 := journalRig(t, work.SchemaKindCoop3)
	s3 := r3.st.states[testWorkID]
	s3.Decisions = []work.Decision{{ID: "d1", Text: "Reports in Russian.", AtMs: 5}, {ID: "d2", Text: "Old rule.", AtMs: 6}}
	r3.st.states[testWorkID] = s3
	if _, err := r3.report(t, exec3, action(t, workbridgev1.Action{Action: workbridgev1.ActionNoteDecision, Text: "Reports in Russian."})); err != nil {
		t.Fatal(err)
	}
	if att := r3.attemptOf(t, exec3); att.RefusalCode != work.CodeDecisionDuplicate || len(r3.st.states[testWorkID].Decisions) != 2 {
		t.Fatalf("a repeat: code %q, %d entries", att.RefusalCode, len(r3.st.states[testWorkID].Decisions))
	}
	r4, exec4 := journalRig(t, work.SchemaKindCoop3)
	r4.st.states[testWorkID] = s3
	if _, err := r4.report(t, exec4, action(t, workbridgev1.Action{Action: workbridgev1.ActionReviseDecisions, Remove: []string{"d9"}})); err != nil {
		t.Fatal(err)
	}
	if att := r4.attemptOf(t, exec4); att.RefusalCode != work.CodeDecisionUnknown {
		t.Fatalf("an unknown id: code %q", att.RefusalCode)
	}
}

// TestARevisionMergesAndRemovesInOneTurn: removal first, then the entries to add, on a journal that has entries.
func TestARevisionMergesAndRemovesInOneTurn(t *testing.T) {
	r, exec := journalRig(t, work.SchemaKindCoop3)
	st := r.st.states[testWorkID]
	st.Decisions = []work.Decision{{ID: "d1", Text: "One.", AtMs: 5}, {ID: "d2", Text: "Two.", AtMs: 6}, {ID: "d3", Text: "Three.", AtMs: 7}}
	r.st.states[testWorkID] = st
	a := workbridgev1.Action{Action: workbridgev1.ActionReviseDecisions, Remove: []string{"d1", "d2"}, Add: []workbridgev1.ActionDecision{{Text: "One and two."}}}
	if _, err := r.report(t, exec, action(t, a)); err != nil {
		t.Fatal(err)
	}
	got := r.st.states[testWorkID].ActiveDecisions()
	if len(got) != 2 || got[0].Text != "Three." || got[1].ID != "d4" || got[1].Text != "One and two." {
		t.Fatalf("active = %+v", got)
	}
}

// TestACoop3TurnThatTookAllItsContinuesStillRecordsTheDecision: when the item took every continue its limit allows, the turn ends with the line of the
// action as its result and the decision is kept: it is never refused for that limit.
func TestACoop3TurnThatTookAllItsContinuesStillRecordsTheDecision(t *testing.T) {
	r, exec := journalRig(t, work.SchemaKindCoop3)
	st := r.st.states[testWorkID]
	for i := range st.Items {
		st.Items[i].Continues = st.Work.Limits.ContinuesPerItem + work.DefaultContinuesPerItem
	}
	r.st.states[testWorkID] = st
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionNoteDecision, Text: "Keep the branch name."})); err != nil {
		t.Fatal(err)
	}
	if got := r.st.states[testWorkID].ActiveDecisions(); len(got) != 1 {
		t.Fatalf("decisions = %+v", r.st.states[testWorkID].Decisions)
	}
	att := r.attemptOf(t, exec)
	if att.Outcome != work.OutcomeSubmitted || att.Result == nil || att.Result.ServiceAction != "noted_decision" {
		t.Fatalf("the turn ended as %q with %+v", att.Outcome, att.Result)
	}
}
