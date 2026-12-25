package hostworker

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// turnToolCaller records how a call of work_tool reached the work core: with the area of the turn or without it.
type turnToolCaller struct {
	plain   int
	inTurn  int
	turnDir string
}

func (*turnToolCaller) OpenParticipant(context.Context, ports.WorkParticipantBinding, string, []string) ([]ports.WorkParticipantReceiptNotice, error) {
	return nil, nil
}

func (*turnToolCaller) ParticipantCall(context.Context, ports.WorkParticipantBinding, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
	return ports.WorkParticipantResponse{}, nil
}

func (*turnToolCaller) CloseParticipant(context.Context, ports.WorkParticipantBinding) error {
	return nil
}

func (*turnToolCaller) CloseParticipantUnstarted(context.Context, ports.WorkParticipantBinding) error {
	return nil
}

func (c *turnToolCaller) RoleToolCall(context.Context, ports.WorkParticipantBinding, ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error) {
	c.plain++
	return ports.WorkParticipantResponse{Status: "applied"}, nil
}

func (c *turnToolCaller) RoleToolCallInTurn(_ context.Context, _ ports.WorkParticipantBinding, _ ports.WorkRoleToolCall, turnDir string) (ports.WorkParticipantResponse, error) {
	c.inTurn++
	c.turnDir = turnDir
	return ports.WorkParticipantResponse{Status: "applied"}, nil
}

// TestTheHostSendsTheAreaOfTheTurnOnlyToACoreThatTakesIt is D-179 item 3 at the host: the session folder of the turn goes with
// a call of work_tool when the live work core names the feature; a core that does not name it, and a turn without a session,
// get the call an older core reads, without the field.
func TestTheHostSendsTheAreaOfTheTurnOnlyToACoreThatTakesIt(t *testing.T) {
	env := ports.Envelope{AttemptID: "a-1", Fence: 1, HostGeneration: 1}
	env.Payload.WorkAttempt = &workskillv1.AttemptRef{WorkID: "w-1", ExecutionRequestID: "ex-1"}
	call := ports.WorkRoleToolCall{Name: "doc_read", Arguments: map[string]string{"path": "/s/tools/attachments/a.docx"}}
	for _, c := range []struct {
		name     string
		takes    bool
		turnDir  string
		wantTurn bool
	}{
		{"a core that takes it", true, "/s/tools", true},
		{"an older core", false, "/s/tools", false},
		{"a turn without a session", true, "", false},
	} {
		caller := &turnToolCaller{}
		state := WorkCoreState{Enabled: true, Live: true, ToolTurnDir: c.takes}
		w := &Worker{cfg: Config{WorkParticipantCaller: caller, WorkCore: func() WorkCoreState { return state }}}
		if _, err := w.callWorkRoleTool(context.Background(), env, c.turnDir, call); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		sent := caller.inTurn == 1 && caller.plain == 0 && caller.turnDir == c.turnDir
		plain := caller.plain == 1 && caller.inTurn == 0
		if (c.wantTurn && !sent) || (!c.wantTurn && !plain) {
			t.Fatalf("%s: plain %d, in turn %d (%q)", c.name, caller.plain, caller.inTurn, caller.turnDir)
		}
	}
	// A host that supervises no work core never sends the field.
	caller := &turnToolCaller{}
	w := &Worker{cfg: Config{WorkParticipantCaller: caller}}
	if _, err := w.callWorkRoleTool(context.Background(), env, "/s/tools", call); err != nil || caller.plain != 1 || caller.inTurn != 0 {
		t.Fatalf("no supervised core: plain %d, in turn %d, %v", caller.plain, caller.inTurn, err)
	}
}

// TestTheAreaOfTheTurnIsTheSessionOfItsProfile: the area a tool is told is the session folder of the profile of the turn, where
// the attached files are copied and the files of the result are read from; a turn without a folder has the session the host made
// for it (O3 of 25 November), and a profile without a session has no area.
func TestTheAreaOfTheTurnIsTheSessionOfItsProfile(t *testing.T) {
	for _, c := range []struct {
		ws   *orch.WorkspaceProfile
		want string
	}{
		{&orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceRead, Folder: "/w", Session: "/s/tools"}, "/s/tools"},
		{&orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceWrite, Folder: "/w", Session: "/s/tools"}, "/s/tools"},
		{&orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceNone}, ""},
		{&orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceNone, Session: "/s/tools"}, "/s/tools"},
		{nil, ""},
	} {
		if got := roleToolTurnDir(c.ws); got != c.want {
			t.Fatalf("%+v: %q, want %q", c.ws, got, c.want)
		}
	}
}

// TestATurnWithoutAFolderGetsTheAreaOfItsTurn: a work turn without a folder (mode none) gets a session beside the home of the turn,
// made private (0700), as a turn with a folder does; it names no folder, the profile stays valid, and the tools of its role are told
// it as the area of the turn.
func TestATurnWithoutAFolderGetsTheAreaOfItsTurn(t *testing.T) {
	f := newWorkFixture(t)
	f.env.Authority.WorkspaceMode, f.env.Authority.GrantedCapabilities = "none", nil
	f.env.Payload.WorkAttempt = &workskillv1.AttemptRef{WorkID: "w", ExecutionRequestID: "ex"}
	asked := len(f.source.asks)
	ws, pin, code := f.run(t)
	if code != "" || ws == nil || pin != nil || ws.Mode != workbridgev1.WorkspaceNone || ws.Folder != "" || !ws.NativeWorkSkills || ws.Validate() != nil || len(f.source.asks) != asked {
		t.Fatalf("profile %+v pin %v code %q", ws, pin, code)
	}
	want := filepath.Join(filepath.Dir(f.turn.Home), "tools")
	if ws.Session != want || roleToolTurnDir(ws) != want {
		t.Fatalf("the session %q, the area %q, want %q", ws.Session, roleToolTurnDir(ws), want)
	}
	info, err := os.Stat(want)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("the session on the disk: %v %v", info, err)
	}
	// A turn whose home cannot hold a session goes on without an area.
	f.turn.Home = filepath.Join(want, "a.file", "home")
	if err := os.WriteFile(filepath.Join(want, "a.file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ws, _, code := f.run(t); code != "" || ws == nil || ws.Session != "" || roleToolTurnDir(ws) != "" {
		t.Fatalf("a session that cannot be made: %+v %q", ws, code)
	}
}
