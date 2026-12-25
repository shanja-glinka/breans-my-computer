package workruntime

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// stagesOnTheWire returns a delegate of three stages posted to the role "member": the second follows the first, the third the
// first and the second.
func stagesOnTheWire(t *testing.T, after ...[]int) string {
	t.Helper()
	parts := []workbridgev1.DelegatedPart{
		{Goal: "stage one", Role: "member"}, {Goal: "stage two", Role: "member"}, {Goal: "stage three", Role: "member"},
	}
	for i, a := range after {
		parts[i+1].After = a
	}
	return action(t, workbridgev1.Action{Action: workbridgev1.ActionDelegate, Parts: parts})
}

// TestTheCooperatorPostsStagesThatFollowEachOtherFromTheWire (IMPL-070, D-126): the numbers of the parts in "after" become the
// child ids the same action creates, and the core queues the stages with the pipeline set.
func TestTheCooperatorPostsStagesThatFollowEachOtherFromTheWire(t *testing.T) {
	r, coopExec, _ := boardRig(t)
	out, err := r.report(t, coopExec, stagesOnTheWire(t, []int{0}, []int{0, 1}))
	if err != nil || !out.Receipt.Applied {
		t.Fatalf("post: applied=%v err=%v", out.Receipt.Applied, err)
	}
	children := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.ParentID == "c2" })
	if len(children) != 3 {
		t.Fatalf("children of c2 = %+v, want three", children)
	}
	byGoal := map[string]work.Item{}
	for _, c := range children {
		byGoal[c.Goal] = c
	}
	one, two, three := byGoal["stage one"], byGoal["stage two"], byGoal["stage three"]
	if len(one.After) != 0 || !slices.Equal(two.After, []string{one.ID}) || !slices.Equal(three.After, []string{one.ID, two.ID}) {
		t.Fatalf("pipelines = %v / %v / %v, want none / [one] / [one two]", one.After, two.After, three.After)
	}
	if one.QueueRole != "member" || two.QueueRole != "member" || three.QueueRole != "member" {
		t.Fatalf("the stages are not all queued: %+v", children)
	}
}

// TestAPipelineOutOfItsBoundsIsAnInvalidAction: a number that is not less than the number of its own part, a negative number
// and too many numbers are refused as an action, before the domain sees them.
func TestAPipelineOutOfItsBoundsIsAnInvalidAction(t *testing.T) {
	many := make([]int, work.MaxAfter+1)
	for i := range many {
		many[i] = 0
	}
	for name, a := range map[string]workbridgev1.Action{
		"itself":    {Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{Goal: "a", Role: "m"}, {Goal: "b", Role: "m", After: []int{1}}}},
		"later":     {Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{Goal: "a", Role: "m", After: []int{1}}, {Goal: "b", Role: "m"}}},
		"negative":  {Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{Goal: "a", Role: "m"}, {Goal: "b", Role: "m", After: []int{-1}}}},
		"too many":  {Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{Goal: "a", Role: "m", After: many}}},
		"first one": {Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{Goal: "a", Role: "m", After: []int{0}}}},
	} {
		err := checkAction(a)
		if !errors.Is(err, errActionOutput) {
			t.Errorf("%s: err = %v, want an invalid action output", name, err)
		}
	}
	ok := workbridgev1.Action{Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{Goal: "a", Role: "m"}, {Goal: "b", Role: "m", After: []int{0}}}}
	if err := checkAction(ok); err != nil {
		t.Fatalf("a pipeline on an earlier part: %v", err)
	}
}

// TestAPipelineSurvivesTheJSONOfTheAction: "after" is read from the action JSON as the model writes it, an action without it
// encodes as it did before the pipeline, and a part that names a participant and follows another is refused by the domain.
func TestAPipelineSurvivesTheJSONOfTheAction(t *testing.T) {
	a, err := parseAction(`{"action":"delegate","parts":[{"goal":"a","assigneeId":"","role":"m"},{"goal":"b","assigneeId":"","role":"m","after":[0]}]}`)
	if err != nil || len(a.Parts) != 2 || !slices.Equal(a.Parts[1].After, []int{0}) || a.Parts[0].After != nil {
		t.Fatalf("parsed action = %+v err=%v", a, err)
	}
	plain := action(t, workbridgev1.Action{Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{Goal: "a", Role: "m"}}})
	if strings.Contains(plain, "after") {
		t.Fatalf("an action without a pipeline encodes %q", plain)
	}

	r, coopExec, _ := boardRig(t)
	named := action(t, workbridgev1.Action{Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{
		{Goal: "a", Role: "member"}, {Goal: "b", AssigneeID: "bob", Role: "member", After: []int{0}},
	}})
	if _, err := r.report(t, coopExec, named); err != nil {
		t.Fatal(err)
	}
	if queued := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.ParentID == "c2" }); len(queued) != 0 {
		t.Fatalf("a refused delegate left children %+v", queued)
	}
}
