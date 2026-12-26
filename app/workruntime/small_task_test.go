package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestASmallTaskTakesFiveTurnsWithAnIndependentCheck runs the shape of the shipped team for a small task (a lead, a maker checked by a
// checker, no cooperator, D-224 item 4) from the request to the answer: five turns (the order, the work, the check, the acceptance and the answer), and the check is another participant's. A returned
// result costs two more.
func TestASmallTaskTakesFiveTurnsWithAnIndependentCheck(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		reject bool
		turns  []string
	}{
		"approved at once": {turns: []string{"lead", "dev", "rev", "lead", "lead"}},
		"returned once":    {reject: true, turns: []string{"lead", "dev", "rev", "dev", "rev", "lead", "lead"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resp := developmentAssembly()
			resp.Roles[0].Workspace = workbridgev1.WorkspaceRead
			uc, r, _, _, _ := assemblyRig(t, resp)
			registerService(t, uc, r, "register", "asm-1")
			// Core announces the protocol of the cooperation for every work; the switch decides only whether the cooperator takes part.
			st := r.st.states[testWorkID]
			st.Work.Coop = true
			r.st.states[testWorkID] = st
			r.send(t, "m", "root", "lead", "Fix the button")
			var turns []string
			returned := false
			for range 10 {
				r.run(t)
				running := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.State == work.ItemRunning })
				if len(running) == 0 {
					break
				}
				if len(running) > 1 {
					t.Fatalf("%d turns at once", len(running))
				}
				item := running[0]
				who := item.AssigneeID
				var act workbridgev1.Action
				switch who {
				case "lead":
					act = workbridgev1.Action{Action: "submit", Text: "The button works, checked on the page", Evidence: []string{"approved by the checker"}}
					if len(item.DependsOn) > 0 {
						part := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.ParentID == "root" && it.State == work.ItemSubmitted })
						if len(part) == 1 {
							act = workbridgev1.Action{Action: "accept_part", ItemID: part[0].ID}
						}
					}
					if len(turns) == 0 {
						act = workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{{Goal: "Fix the button", AssigneeID: "dev"}}}
					}
				case "dev":
					act = workbridgev1.Action{Action: "submit", Text: "Fixed", Evidence: []string{"project_look, run 1: ok"}}
				case "rev":
					act = workbridgev1.Action{Action: "review_verdict", Verdict: "approved", Remarks: "Went through the page"}
					if tc.reject && !returned {
						returned = true
						act = workbridgev1.Action{Action: "review_verdict", Verdict: "changes_requested", Remarks: "The list comes back after a reload"}
					}
				default:
					t.Fatalf("an unexpected participant %q got a turn", who)
				}
				out, err := r.report(t, r.execOf(t, item.ID), action(t, act))
				if err != nil || !out.Receipt.Applied {
					t.Fatalf("%s %s: %+v, %v", who, act.Action, out, err)
				}
				turns = append(turns, who)
			}
			if len(turns) != len(tc.turns) {
				t.Fatalf("turns %v, want %v", turns, tc.turns)
			}
			for i := range turns {
				if turns[i] != tc.turns[i] {
					t.Fatalf("turns %v, want %v", turns, tc.turns)
				}
			}
			for _, it := range r.st.states[testWorkID].Items {
				if it.ParentID == "root" && it.State != work.ItemDone {
					t.Fatalf("the independently checked part ended %s, want it accepted by the lead", it.State)
				}
				if it.ID == "root" && it.State != work.ItemSubmitted {
					t.Fatalf("the request ended %s, want the answer to be handed to the owner", it.State)
				}
			}
		})
	}
}
