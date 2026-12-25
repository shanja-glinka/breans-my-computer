package workruntime

import (
	"errors"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestRetaskFromTheWire (IMPL-070, D-126): the cooperator rewrites the goal of a task below its own item that nobody has started;
// the task keeps its executor and state, its revision moves, and the turn of the cooperator ends with a result.
func TestRetaskFromTheWire(t *testing.T) {
	r, exec := cooperatorRig(t)
	before := r.item(t, "g1")
	out, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionRetask, ItemID: "g1", Text: "the part, better described"}))
	if err != nil || !out.Receipt.Applied {
		t.Fatalf("retask: applied=%v err=%v", out.Receipt.Applied, err)
	}
	got := r.item(t, "g1")
	if got.Goal != "the part, better described" || got.AssigneeID != "bob" || got.State != before.State || got.Revision != before.Revision+1 {
		t.Fatalf("g1 = %+v, was %+v", got, before)
	}
	if att := r.attemptOf(t, exec); att.Outcome != work.OutcomeSubmitted || att.Result == nil {
		t.Fatalf("the turn of the cooperator = %+v, want a submitted result", att)
	}
}

// TestRetaskIsRefusedWhereTheDomainRefuses: an item that is not a task below the cooperator's own, one that does not exist and
// one that already had an attempt keep their goal, and the turn ends as an invalid action output with the code of the refusal.
func TestRetaskIsRefusedWhereTheDomainRefuses(t *testing.T) {
	for name, itemID := range map[string]string{"an unknown item": "ghost", "an item of the cooperator itself": "c1"} {
		r, exec := cooperatorRig(t)
		if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionRetask, ItemID: itemID, Text: "x"})); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if c2 := r.item(t, "c2"); c2.FailureReason != work.ReasonInvalidActionOutput {
			t.Errorf("%s: the turn ended %s/%q, want an invalid action output", name, c2.State, c2.FailureReason)
		}
		if g1 := r.item(t, "g1"); g1.Goal != "part" {
			t.Errorf("%s: g1 has goal %q", name, g1.Goal)
		}
	}
	// A task that already had an attempt keeps its goal.
	r, exec := cooperatorRig(t)
	r.schedule(t)
	if _, ok := r.st.states[testWorkID].Item("g1"); !ok || len(r.st.states[testWorkID].Attempts) < 4 {
		t.Fatalf("g1 has no attempt after the schedule: %d attempts", len(r.st.states[testWorkID].Attempts))
	}
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionRetask, ItemID: "g1", Text: "x"})); err != nil {
		t.Fatal(err)
	}
	if g1 := r.item(t, "g1"); g1.Goal != "part" {
		t.Errorf("a started task has goal %q", g1.Goal)
	}
}

// TestRetaskIsTheCooperatorsAlone (K121): no schema but coop1 has the action, so a member of a work, the ambient and a run of
// before cooperation are refused it as they are refused assign.
func TestRetaskIsTheCooperatorsAlone(t *testing.T) {
	a := workbridgev1.Action{Action: workbridgev1.ActionRetask, ItemID: "g1", Text: "x"}
	for kind, ok := range map[string]bool{
		"": false, work.SchemaKindV1: false, work.SchemaKindV2: false, work.SchemaKindAmbient1: false, work.SchemaKindCoop1: true,
	} {
		err := allowedBySchema(kind, a)
		if (err == nil) != ok {
			t.Errorf("schema %q with retask: %v, want allowed=%v", kind, err, ok)
		}
		if !ok && !errors.Is(err, errActionOutput) {
			t.Errorf("schema %q refuses retask with %v, want an invalid action output", kind, err)
		}
	}
}

// TestActionBoundsOfRetask: a retask needs its item and its goal, a goal and an id stay within their bounds, and the other
// fields of the action are dropped.
func TestActionBoundsOfRetask(t *testing.T) {
	for name, a := range map[string]workbridgev1.Action{
		"without an item":   {Action: workbridgev1.ActionRetask, Text: "g"},
		"without a goal":    {Action: workbridgev1.ActionRetask, ItemID: "i"},
		"goal too long":     {Action: workbridgev1.ActionRetask, ItemID: "i", Text: strings.Repeat("g", work.MaxTextBytes+1)},
		"goal with a NUL":   {Action: workbridgev1.ActionRetask, ItemID: "i", Text: "g\x00"},
		"id with a NUL":     {Action: workbridgev1.ActionRetask, ItemID: "i\x00", Text: "g"},
		"assignments aside": {Action: workbridgev1.ActionRetask, ItemID: "i", Text: "g", Assignments: []workbridgev1.Assignment{{ItemID: "i", AssigneeID: "p"}}},
	} {
		if err := checkAction(a); !errors.Is(err, errActionOutput) {
			t.Errorf("%s: %v, want an invalid action output", name, err)
		}
	}
	good := workbridgev1.Action{Action: workbridgev1.ActionRetask, ItemID: "i", Text: strings.Repeat("g", work.MaxTextBytes), Remarks: "noise", Question: "noise"}
	if err := checkAction(good); err != nil {
		t.Fatalf("a retask at its bounds: %v", err)
	}
	if n := normalizeAction(good); n.ItemID != "i" || n.Text != good.Text || n.Remarks != "" || n.Question != "" {
		t.Errorf("normalized = %+v", n)
	}
}
