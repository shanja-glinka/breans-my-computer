package workruntime

import (
	"fmt"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestAcceptPartEndsTheBoardTurnInBothPromptVersions(t *testing.T) {
	for _, version := range []int{12, 13} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			r := engineeringDevelopmentRig(t, version == 13)
			r.developmentTurn(t, "lead", workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{{Goal: "Deliver", AssigneeID: work.CooperatorID}}})
			board := r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{{Goal: "Plan", Role: "analyst"}}})
			part := r.developmentTurn(t, "analyst", workbridgev1.Action{Action: "submit", Text: "Plan ready", Evidence: []string{"plan", `{"goal":"Add x","check":"go test ./x","files":["src/x"]}`}})
			r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "accept_part", ItemID: part.ID})

			state := r.st.states[testWorkID]
			for _, attempt := range state.Attempts {
				if attempt.ItemID == board.ID && attempt.Result != nil {
					t.Fatalf("acceptance submitted the board: %+v", attempt.Result)
				}
			}
			if got := r.item(t, board.ID); got.State != work.ItemReady {
				t.Fatalf("the board cannot take its next turn: %+v", got)
			}
		})
	}
}

func TestAcceptAndDelegateRollBackTogetherThenApplyOnce(t *testing.T) {
	r := engineeringDevelopmentRig(t, true)
	r.developmentTurn(t, "lead", workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{{Goal: "Deliver", AssigneeID: work.CooperatorID}}})
	board := r.developmentTurn(t, work.CooperatorID, workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{{Goal: "Plan", Role: "analyst"}}})
	part := r.developmentTurn(t, "analyst", workbridgev1.Action{Action: "submit", Text: "Plan ready", Evidence: []string{"plan", `{"goal":"Add x","check":"go test ./x","files":["src/x"]}`}})
	r.run(t)
	state := r.st.states[testWorkID]
	exec := r.execOf(t, board.ID)
	in := workbridgev1.Action{
		Action: workbridgev1.ActionDelegate, Accept: []string{part.ID},
		Parts: []workbridgev1.DelegatedPart{
			{Goal: developmentAssignment, Role: "executor", AfterItems: []string{part.ID}},
			{Goal: "Check the entire original scenario", Role: "acceptor", After: []int{0}, AfterItems: []string{part.ID}},
		},
	}
	act, err := parseAction(action(t, in))
	if err != nil {
		t.Fatal(err)
	}
	next, evs, outs, err := applyAction(state, "engineer", exec, act, 1000)
	if work.RefusalCode(err) != work.CodeDecisionRequired || len(evs)+len(outs) != 0 {
		t.Fatalf("a refused delegation left effects: events %v, outgoing %v, error %v", evs, outs, err)
	}
	if got, _ := next.Item(part.ID); got.State != work.ItemSubmitted {
		t.Fatalf("refused delegation accepted part: %+v", got)
	}
	in.Decision = &workbridgev1.ActionCooperatorDecision{Breaks: "Existing routes", Verify: "Check the route", Simpler: "One handler", Undo: "Restore the previous handler"}
	body := action(t, in)
	first, err := r.report(t, exec, body)
	if err != nil || !first.Receipt.Applied {
		t.Fatalf("accept and delegate: applied=%v, error=%v", first.Receipt.Applied, err)
	}
	if got := r.item(t, part.ID); got.State != work.ItemDone {
		t.Fatalf("combined action did not accept the plan: %+v", got)
	}
	var written int
	for _, item := range first.State.Items {
		if item.ParentID == board.ID && item.Role == "executor" && strings.Contains(item.Goal, in.Decision.Verify) {
			written++
		}
	}
	if written != 1 {
		t.Fatalf("decision reached %d writing tasks", written)
	}
	replay, err := r.report(t, exec, body)
	if err != nil || !replay.Receipt.Replayed || len(replay.State.Items) != len(first.State.Items) {
		t.Fatalf("combined action replay: replayed=%v, error=%v", replay.Receipt.Replayed, err)
	}
}

func TestCommonReadAttemptKeepsItsNativeBindingWithoutAProjectBox(t *testing.T) {
	state := work.State{
		Items: []work.Item{{ID: "reading-task", ParentID: "board"}},
		Attempts: []work.Attempt{{
			ID: "attempt", ItemID: "reading-task", ExecutionRequestID: "reading",
			Snapshot: work.Snapshot{ProjectRead: true},
		}},
		Project: &work.Project{Boxes: true, Groups: []work.ProjectGroup{{Board: "board"}}},
	}
	if key, _ := state.ProjectBox("reading-task"); key == "" {
		t.Fatal("the fixture must have an isolated project box for an ordinary participant")
	}
	meta := skillMetadata{Binding: workskillv1.Binding{Ref: workskillv1.AttemptRef{ExecutionRequestID: "reading"}}}
	if !meta.matchesProject(state, "reading-task") {
		t.Fatal("the prepared turn was invalidated because it used the common Work folder")
	}
	state.Attempts[0].Snapshot.ProjectRead = false
	if meta.matchesProject(state, "reading-task") {
		t.Fatal("a turn without a frozen read request was allowed to skip the binding to its project box")
	}
}

// engineeringDevelopmentRig freezes the corresponding local capabilities for the two prompt versions.
func engineeringDevelopmentRig(t *testing.T, engineer bool) *rig {
	t.Helper()
	r := developmentRig(t)
	state := r.st.states[testWorkID]
	state.Work.Resources, state.Work.Decisions, state.Work.Handoff, state.Work.Engineer = true, true, true, engineer
	for i := range state.Work.Participants {
		member := &state.Work.Participants[i]
		if member.ID == "dev" {
			member.RoleGrants = []work.RoleGrant{{
				Key: "executor", Workspace: workbridgev1.WorkspaceWrite, Capabilities: []string{workbridgev1.CapabilityWorkspaceWrite},
			}}
		}
	}
	r.st.states[testWorkID] = state
	return r
}
