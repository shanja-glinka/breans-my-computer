package workruntime

import (
	"context"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// placeExec records the place each run of a check is told.
type placeExec struct{ places []ToolPlace }

// Run records the place of the run and reports that the program exited with 0.
func (e *placeExec) Run(ctx context.Context, _ string, _ workrole.Tool, _ map[string]string, _ time.Duration) (ToolRun, error) {
	place, _ := ToolPlaceFrom(ctx)
	e.places = append(e.places, place)
	return ToolRun{ExitCode: 0}, nil
}

// TestACheckOfTheResultReadsNoWiderThanTheParticipant is the review r4, finding 6: a check of the result runs with the access of
// the participant who hands the result in, at most read; a participant without access, without a known grant or with an unknown
// mode gets none.
func TestACheckOfTheResultReadsNoWiderThanTheParticipant(t *testing.T) {
	ctx := context.Background()
	tools := newMemTools()
	check := workrole.Tool{Name: "check_done", Purpose: "Tell whether done.txt exists.", WhenToUse: "Before handing in.", Command: "/bin/true", ChecksResult: true}
	if err := tools.ReplaceRoleTools(ctx, "w1", map[string][]workrole.Tool{"dev": {check}}); err != nil {
		t.Fatal(err)
	}
	tools.owners["w1"] = "o1"
	exec := &placeExec{}
	checks := NewResultChecks(tools, placeFolders{"/work/folder", workbridgev1.WorkspaceWrite}, exec, noDecisionClock{}, "/home")
	for i, c := range []struct {
		grant *string
		want  string
	}{
		{new(workbridgev1.WorkspaceWrite), workbridgev1.WorkspaceRead},
		{new(workbridgev1.WorkspaceRead), workbridgev1.WorkspaceRead},
		{new(workbridgev1.WorkspaceNone), workbridgev1.WorkspaceNone},
		{new("all"), workbridgev1.WorkspaceNone},
		{nil, workbridgev1.WorkspaceNone},
	} {
		p := work.Participant{ID: "p1"}
		if c.grant != nil {
			p.RoleGrants = []work.RoleGrant{{Key: "dev", Workspace: *c.grant}}
		}
		exID := "ex-" + string(rune('a'+i))
		st := work.State{
			Work:     work.Work{ID: "w1", OwnerID: "o1", Participants: []work.Participant{p}},
			Attempts: []work.Attempt{{ExecutionRequestID: exID, ParticipantID: "p1", Snapshot: work.Snapshot{Role: "dev"}}},
		}
		if _, err := checks.run(ctx, st, workskillv1.Binding{Ref: workskillv1.AttemptRef{ExecutionRequestID: exID}}, "dev"); err != nil {
			t.Fatal(err)
		}
		got := exec.places[len(exec.places)-1]
		if got.Mode != c.want || (c.want == workbridgev1.WorkspaceNone) != (got.Folder == "") {
			t.Errorf("grant %v: place %+v, want mode %s", c.grant, got, c.want)
		}
	}
}
