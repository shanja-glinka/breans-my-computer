package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type placeFolders struct{ path, mode string }

func (f placeFolders) Folder(context.Context, string) (path, mode string, found bool, err error) {
	return f.path, f.mode, f.path != "", nil
}

// TestThePlaceOfAToolIsTheLowerOfTheFolderAndTheGrant is D-179 item 3: a tool writes the work folder only when both the
// folder and the grant of the role are write; a role with no known grant reads it; a work without a folder gives none.
func TestThePlaceOfAToolIsTheLowerOfTheFolderAndTheGrant(t *testing.T) {
	cases := []struct {
		folder, folderMode, roleMode, want string
	}{
		{"/w", "write", "write", "write"},
		{"/w", "write", "read", "read"},
		{"/w", "write", "none", "none"},
		{"/w", "write", "", "read"},
		{"/w", "read", "write", "read"},
		{"/w", "none", "write", "none"},
		{"", "", "write", "none"},
	}
	for _, c := range cases {
		got, err := toolPlace(context.Background(), placeFolders{c.folder, c.folderMode}, "w", c.roleMode)
		if err != nil || got.Mode != c.want || (got.Mode == "none") != (got.Folder == "") || got.TurnDir != "" {
			t.Fatalf("%+v: %+v %v", c, got, err)
		}
	}
	if got, _ := toolPlace(context.Background(), nil, "w", "write"); got.Mode != "none" {
		t.Fatalf("no folders: %+v", got)
	}
	place, ok := ToolPlaceFrom(WithToolPlace(context.Background(), ToolPlace{Folder: "/w", Mode: "read"}))
	if !ok || place.Folder != "/w" {
		t.Fatal("the place does not travel in the context")
	}
	if _, ok := ToolPlaceFrom(context.Background()); ok {
		t.Fatal("a place out of nothing")
	}
	state := work.State{Work: work.Work{Participants: []work.Participant{{ID: "p", Roles: []string{"lawyer"}, RoleGrants: []work.RoleGrant{{Key: "lawyer", Workspace: "write"}}}}}}
	if got := grantedWorkspace(state, work.Attempt{ParticipantID: "p", Snapshot: work.Snapshot{Role: "lawyer"}}); got != "write" {
		t.Fatalf("grant %q", got)
	}
	if got := grantedWorkspace(state, work.Attempt{ParticipantID: "p", Snapshot: work.Snapshot{Role: "other"}}); got != "" {
		t.Fatalf("no grant %q", got)
	}
}
