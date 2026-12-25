package workruntime

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// everyField is the answer of a run to the strict schema: every property is present and the ones that the action does
// not use hold prose or values instead of null (a live Codex run of IMPL-067 B4 did this).
const everyField = `"text":"t","evidence":["e"],"question":"q","addressedTo":"someone","parts":[{"goal":"g","assigneeId":"dev","role":"analyst"}],"handoverTo":"dev","verdict":"changes_requested","remarks":"r"`

// TestParseActionKeepsOnlyTheFieldsOfItsKind checks that the fields of another action are ignored, not refused: the
// action field decides the meaning, and nothing else reaches the operation of the domain.
func TestParseActionKeepsOnlyTheFieldsOfItsKind(t *testing.T) {
	part := workbridgev1.DelegatedPart{Goal: "g", AssigneeID: "dev", Role: "analyst"}
	cases := []workbridgev1.Action{
		{Action: "submit", Text: "t", Evidence: []string{"e"}},
		{Action: "ask", Question: "q", AddressedTo: "someone"},
		{Action: "delegate", Parts: []workbridgev1.DelegatedPart{part}},
		{Action: "propose_handover", Text: "t", HandoverTo: "dev"},
		{Action: "accept_handover", Text: "t"},
		{Action: "review_verdict", Verdict: "changes_requested", Remarks: "r"},
	}
	for _, want := range cases {
		t.Run(want.Action, func(t *testing.T) {
			got, err := parseAction(`{"action":"` + want.Action + `",` + everyField + `}`)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, %v; want %+v", got, err, want)
			}
		})
	}
}

// TestParseActionAcceptsTheLiveRunAnswer checks the answer that a real run gave to a submit: nulls for the unused
// properties and remarks equal to text.
func TestParseActionAcceptsTheLiveRunAnswer(t *testing.T) {
	live := `{"action":"submit","addressedTo":null,"evidence":["no script contents were provided"],"handoverTo":null,"parts":null,` +
		`"question":null,"remarks":"I cannot read the script.","text":"I cannot read the script.","verdict":null}`
	got, err := parseAction(live)
	if err != nil || got.Action != "submit" || got.Text != "I cannot read the script." || got.Remarks != "" || len(got.Evidence) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

// TestParseActionStillRefusesWhatTheKindNeedsAndTheBounds checks that tolerating unused fields leaves the bounds of
// every field and the required fields of the kind as they were.
func TestParseActionStillRefusesWhatTheKindNeedsAndTheBounds(t *testing.T) {
	long := strings.Repeat("a", work.MaxTextBytes+1)
	manyParts := strings.Repeat(`{"goal":"g","assigneeId":"dev"},`, work.MaxDelegatedParts+1)
	cases := map[string]string{
		"submit without text":            `{"action":"submit","remarks":"r","question":"q"}`,
		"ask without question":           `{"action":"ask","text":"t","remarks":"r"}`,
		"delegate without parts":         `{"action":"delegate","text":"t","parts":null}`,
		"proposal without recipient":     `{"action":"propose_handover","text":"t","addressedTo":"dev"}`,
		"verdict action without verdict": `{"action":"review_verdict","remarks":"r","text":"t"}`,
		"unknown action":                 `{"action":"teleport",` + everyField + `}`,
		"unknown key":                    `{"action":"submit","text":"t","mood":"good"}`,
		"data after the object":          `{"action":"submit","text":"t"} x`,
		"long unused text":               `{"action":"submit","text":"t","question":"` + long + `"}`,
		"long unused remarks":            `{"action":"ask","question":"q","remarks":"` + long + `"}`,
		"long unused verdict":            `{"action":"submit","text":"t","verdict":"` + long + `"}`,
		"long unused id":                 `{"action":"submit","text":"t","handoverTo":"` + strings.Repeat("a", 1<<12) + `"}`,
		"unused evidence over its bound": `{"action":"ask","question":"q","evidence":["` + strings.Repeat("a", work.MaxEvidenceBytes+1) + `"]}`,
		"too many unused parts":          `{"action":"submit","text":"t","parts":[` + strings.TrimSuffix(manyParts, ",") + `]}`,
		"unused part out of bounds":      `{"action":"submit","text":"t","parts":[{"goal":"` + long + `","assigneeId":"dev"}]}`,
	}
	for name, output := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseAction(output); !errors.Is(err, errActionOutput) {
				t.Fatalf("err = %v, want errActionOutput", err)
			}
		})
	}
}

// TestActionsWithUnusedFieldsApplyWithoutTheirEffects runs each kind with every field filled and checks that it is
// applied as its own kind: the unused fields neither refuse the action nor change what it does.
func TestActionsWithUnusedFieldsApplyWithoutTheirEffects(t *testing.T) {
	filled := func(kind, extra string) string {
		return `{"action":"` + kind + `",` + extra + `}`
	}
	t.Run("submit", func(t *testing.T) {
		r := newRig()
		r.registerRoles(t)
		r.send(t, "c1", "item-1", "dev", "build the feature")
		r.run(t)
		extra := `"text":"done","evidence":["go test ok"],"addressedTo":"lead","handoverTo":"rev","remarks":"stray","verdict":"approved",` +
			`"parts":[{"goal":"stray","assigneeId":"rev","role":"reviewer"}],"question":"stray?"`
		if _, err := r.report(t, r.execOf(t, "item-1"), filled("submit", extra)); err != nil {
			t.Fatal(err)
		}
		if it := r.item(t, "item-1"); it.State != work.ItemSubmitted || it.FailureReason != "" {
			t.Fatalf("item = %s %q, want submitted", it.State, it.FailureReason)
		}
		if got := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.ParentID == "item-1" || it.FixOf == "item-1" }); len(got) != 0 {
			t.Fatalf("a stray field created items: %+v", got)
		}
		if got := len(r.st.states[testWorkID].Questions); got != 0 {
			t.Fatalf("a stray question was stored: %d", got)
		}
	})

	t.Run("ask", func(t *testing.T) {
		r := newRig()
		r.registerRoles(t)
		r.send(t, "c1", "item-1", "dev", "build the feature")
		r.run(t)
		extra := `"text":"note","question":"which database?","evidence":["e"],"addressedTo":null,"handoverTo":"rev","remarks":"stray",` +
			`"verdict":"approved","parts":[{"goal":"stray","assigneeId":"rev"}]`
		if _, err := r.report(t, r.execOf(t, "item-1"), filled("ask", extra)); err != nil {
			t.Fatal(err)
		}
		st := r.st.states[testWorkID]
		it := r.item(t, "item-1")
		if it.State != work.ItemWaiting || it.WaitReason != work.WaitQuestion || len(st.Questions) != 1 {
			t.Fatalf("after ask: %s/%s, questions %d", it.State, it.WaitReason, len(st.Questions))
		}
		if q := st.Questions[0]; q.Text != "which database?" {
			t.Fatalf("question = %q", q.Text)
		}
		if got := itemsWhere(st, func(c work.Item) bool { return c.ParentID == "item-1" }); len(got) != 0 {
			t.Fatalf("stray parts created children: %+v", got)
		}
	})

	t.Run("delegate", func(t *testing.T) {
		r := newRig()
		r.registerRoles(t)
		r.send(t, "c1", "item-1", "dev", "split the work")
		r.run(t)
		extra := `"parts":[{"goal":"analyse","assigneeId":"dev","role":"analyst"}],"text":"note","evidence":["e"],"question":"q?","addressedTo":"lead","handoverTo":"rev","verdict":"approved","remarks":"stray"`
		if _, err := r.report(t, r.execOf(t, "item-1"), filled("delegate", extra)); err != nil {
			t.Fatal(err)
		}
		st := r.st.states[testWorkID]
		children := itemsWhere(st, func(c work.Item) bool { return c.ParentID == "item-1" })
		if len(children) != 1 || children[0].Role != "analyst" || children[0].AssigneeID != "dev" || len(st.Questions) != 0 {
			t.Fatalf("children = %+v, questions %d", children, len(st.Questions))
		}
		if parent := r.item(t, "item-1"); parent.State != work.ItemWaiting || parent.WaitReason != work.WaitDependency || parent.HandoverTo != "" {
			t.Fatalf("parent: %s/%s handover %q", parent.State, parent.WaitReason, parent.HandoverTo)
		}
	})

	t.Run("review verdict", func(t *testing.T) {
		r := newRig()
		r.registerRoles(t)
		r.send(t, "c1", "item-1", "dev", "build the feature")
		r.run(t)
		if _, err := r.report(t, r.execOf(t, "item-1"), action(t, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "done v1"})); err != nil {
			t.Fatal(err)
		}
		reviews := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.ReviewOf == "item-1" })
		if len(reviews) != 1 {
			t.Fatalf("review items = %+v", reviews)
		}
		r.run(t)
		extra := `"verdict":"changes_requested","remarks":"add a test","text":"note","evidence":["e"],"question":"q?","addressedTo":"lead","handoverTo":"rev","parts":[{"goal":"stray","assigneeId":"rev"}]`
		if _, err := r.report(t, r.execOf(t, reviews[0].ID), filled("review_verdict", extra)); err != nil {
			t.Fatal(err)
		}
		st := r.st.states[testWorkID]
		fixes := itemsWhere(st, func(it work.Item) bool { return it.FixOf == "item-1" })
		if len(fixes) != 1 || fixes[0].AssigneeID != "dev" {
			t.Fatalf("fix items = %+v, want one for dev", fixes)
		}
		if got := itemsWhere(st, func(it work.Item) bool { return it.ParentID == reviews[0].ID }); len(got) != 0 || len(st.Questions) != 0 {
			t.Fatalf("stray fields created %+v / %d questions", got, len(st.Questions))
		}
	})

	t.Run("propose handover", func(t *testing.T) {
		r := newRig()
		r.registerRoles(t)
		r.send(t, "c1", "item-1", "lead", "coordinate it")
		r.run(t)
		extra := `"handoverTo":"dev","text":"dev knows it","evidence":["e"],"question":"q?","addressedTo":"lead","verdict":"approved","remarks":"stray","parts":[{"goal":"stray","assigneeId":"rev"}]`
		if _, err := r.report(t, r.execOf(t, "item-1"), filled("propose_handover", extra)); err != nil {
			t.Fatal(err)
		}
		st := r.st.states[testWorkID]
		if it := r.item(t, "item-1"); it.HandoverTo != "dev" || it.State != work.ItemSubmitted || len(st.Questions) != 0 {
			t.Fatalf("after propose: handover %q, %s", it.HandoverTo, it.State)
		}
	})
}
