package hostworker

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// skillRunnerStub is the host's role runner with the Work execution of skill commands; its local policy refuses one exact fingerprint.
type skillRunnerStub struct {
	*personalRoleRunnerStub
	refused        string
	skillCalls     int
	folder, turn   string
	scopedCalls    int
	ranTool        orchv1.PersonalRoleTool
	ranFingerprint string
}

func (s *skillRunnerStub) RunSkillPersonalRole(_ context.Context, folder, turnDir string, tool orchv1.PersonalRoleTool, _ map[string]string) (ports.PersonalRoleToolResult, error) {
	s.skillCalls++
	s.folder, s.turn, s.ranTool = folder, turnDir, tool
	return ports.PersonalRoleToolResult{Output: "created out/week.xlsx"}, nil
}

func (s *skillRunnerStub) RunScopedPersonalRole(context.Context, string, orchv1.PersonalRoleTool, map[string]string, ScopedRoleRun) (ports.PersonalRoleToolResult, error) {
	s.scopedCalls++
	return ports.PersonalRoleToolResult{Code: "tool_refused"}, nil
}

// PersonalRoleToolFingerprint is the host's fingerprint of a frozen command: the Work fingerprint of the same command (roletoolrun).
func (s *skillRunnerStub) PersonalRoleToolFingerprint(tool orchv1.PersonalRoleTool) (string, error) {
	canonical := workrole.Tool{
		Name: tool.Name, Purpose: tool.Purpose, WhenToUse: tool.WhenToUse, Command: tool.Command, ChangesState: tool.ChangesState,
		ChecksResult: tool.ChecksResult, ChecksBatch: tool.ChecksBatch, ImageOutputVersion: tool.ImageOutputVersion,
	}
	for _, a := range tool.Arguments {
		canonical.Arguments = append(canonical.Arguments, workrole.ToolArgument{Name: a.Name, Description: a.Description, Required: a.Required})
	}
	s.ranFingerprint = canonical.Fingerprint()
	return s.ranFingerprint, nil
}

func (s *skillRunnerStub) PersonalRoleToolAllowed(_ context.Context, _, fingerprint string) (bool, error) {
	return fingerprint != s.refused, nil
}

// officeDocsTool is a command of the library skill for documents and tables as Work holds it.
func officeDocsTool(t *testing.T, name string) workrole.Tool {
	t.Helper()
	raw, err := os.ReadFile("../../shared/assemblies/library/skills/office-docs.tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var tools []workrole.Tool
	if err := json.Unmarshal(raw, &tools); err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("office-docs has no %s", name)
	return workrole.Tool{}
}

// frozenSkillTool is the command as a helper's grant freezes it from the catalog: every field of the fingerprint kept (IMPL-085 F03).
func frozenSkillTool(tool workrole.Tool) orchv1.PersonalRoleTool {
	out := orchv1.PersonalRoleTool{
		Name: tool.Name, Purpose: tool.Purpose, WhenToUse: tool.WhenToUse, Command: tool.Command, ChangesState: tool.ChangesState,
		ChecksResult: tool.ChecksResult, ChecksBatch: tool.ChecksBatch, ImageOutputVersion: tool.ImageOutputVersion,
		SkillRef: "skill:0b1c2d3e-0000-4000-8000-000000000001",
	}
	for _, a := range tool.Arguments {
		out.Arguments = append(out.Arguments, orchv1.PersonalRoleToolArgument{Name: a.Name, Description: a.Description, Required: a.Required})
	}
	return out
}

func helperSkillEnvelope(tool orchv1.PersonalRoleTool) ports.Envelope {
	env := personalRoleEnvelope()
	env.Payload.LoopParent = &orchv1.LoopParent{TaskID: "parent", ActionKey: "thread:turn:computer", CallID: "computer", Workspace: true}
	env.Payload.PersonalRole = &orchv1.PersonalRoleGrant{
		Version: orchv1.PersonalRoleGrantVersion, BindingGeneration: 1, RoleRevisionID: "skills:child", RoleDigest: "digest",
		CommandScope: orchv1.CommandScopeProtected, Tools: []orchv1.PersonalRoleTool{tool},
	}
	return env
}

// The Excel command of the library skill runs in the helper's folder through the Work execution, after the same check of the call, the
// same fingerprint and the same journal; the owner's refusal of that command in Work stops it in the helper too (IMPL-085 F02, F03).
func TestSkillCommandRunsInTheHelperFolderUnderTheWorkFingerprint(t *testing.T) {
	work := officeDocsTool(t, "doc_from_table")
	frozen := frozenSkillTool(work)
	env := helperSkillEnvelope(frozen)
	call := ports.PersonalRoleToolCall{ToolName: "doc_from_table", Arguments: map[string]string{"source": "week.csv", "output": "out/week.xlsx"}}
	place := helperPlace{Folder: "/state/sessions/a/files", TurnDir: "/state/sessions/a/tools"}

	runner := &skillRunnerStub{personalRoleRunnerStub: &personalRoleRunnerStub{}}
	w := &Worker{cfg: Config{HostID: "owner-host", PersonalRoleRunner: runner}}
	link := &personalRoleLinkStub{allowed: true}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	result, err := w.callPersonalRoleTool(withHelperPlace(ctx, place), cancel, link, env, place.Folder, call)
	if err != nil || !result.Allowed || runner.skillCalls != 1 || runner.scopedCalls != 0 || link.calls != 1 ||
		runner.folder != place.Folder || runner.turn != place.TurnDir || runner.ranFingerprint != work.Fingerprint() ||
		len(runner.finishOutcome) != 1 || runner.finishOutcome[0] != ports.PersonalRoleToolOutcomeSucceeded {
		t.Fatalf("skill command: %+v %v; runner %+v", result, err, runner)
	}

	refusing := &skillRunnerStub{personalRoleRunnerStub: &personalRoleRunnerStub{}, refused: work.Fingerprint()}
	w = &Worker{cfg: Config{HostID: "owner-host", PersonalRoleRunner: refusing}}
	result, err = w.callPersonalRoleTool(withHelperPlace(ctx, place), cancel, &personalRoleLinkStub{allowed: true}, env, place.Folder, call)
	if err != nil || result.Code != "tool_refused" || refusing.skillCalls != 0 ||
		len(refusing.finishOutcome) != 1 || refusing.finishOutcome[0] != ports.PersonalRoleToolOutcomeRefused {
		t.Fatalf("the owner's Work refusal did not stop the helper's command: %+v %v", result, err)
	}

	// The optional argument of doc_part stays optional, so its fingerprint is the one Work shows the owner.
	part := officeDocsTool(t, "doc_part")
	partEnv := helperSkillEnvelope(frozenSkillTool(part))
	partRunner := &skillRunnerStub{personalRoleRunnerStub: &personalRoleRunnerStub{}}
	w = &Worker{cfg: Config{HostID: "owner-host", PersonalRoleRunner: partRunner}}
	partCall := ports.PersonalRoleToolCall{ToolName: "doc_part", Arguments: map[string]string{"path": "a.docx", "from": "3"}}
	if result, err := w.callPersonalRoleTool(withHelperPlace(ctx, place), cancel, &personalRoleLinkStub{allowed: true}, partEnv, place.Folder, partCall); err != nil ||
		!result.Allowed || partRunner.ranFingerprint != part.Fingerprint() {
		t.Fatalf("optional argument changed the command: %+v %v", result, err)
	}

	noFolder := &skillRunnerStub{personalRoleRunnerStub: &personalRoleRunnerStub{}}
	w = &Worker{cfg: Config{HostID: "owner-host", PersonalRoleRunner: noFolder}}
	result, err = w.callPersonalRoleTool(ctx, cancel, &personalRoleLinkStub{allowed: true}, env, "/somewhere", call)
	if err != nil || result.Code != "tool_refused" || noFolder.skillCalls != 0 || noFolder.scopedCalls != 0 {
		t.Fatalf("a skill command ran outside a helper's folder: %+v %v", result, err)
	}
}

// A command the author wrote into the personal role itself runs in the helper's folder as a command of a skill does (D-156 item 3), and is
// refused without ending the turn where there is no folder; the desktop commands of Breans keep the scope of a protected turn.
func TestTheRolesOwnCommandRunsInTheHelperFolder(t *testing.T) {
	own := orchv1.PersonalRoleTool{Name: "system_name", Purpose: "Names the system", WhenToUse: "Asked for the system", Command: "uname -sr"}
	desktop := own
	desktop.Name, desktop.Command = "list_windows", "agent-desktop list-windows"
	place := helperPlace{Folder: "/state/sessions/a/files", TurnDir: "/state/sessions/a/tools"}
	run := func(ctx context.Context, tool orchv1.PersonalRoleTool) (ports.PersonalRoleToolResult, *skillRunnerStub, error) {
		t.Helper()
		runner := &skillRunnerStub{personalRoleRunnerStub: &personalRoleRunnerStub{}}
		w := &Worker{cfg: Config{HostID: "owner-host", PersonalRoleRunner: runner}}
		ctx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		result, err := w.callPersonalRoleTool(ctx, cancel, &personalRoleLinkStub{allowed: true}, helperSkillEnvelope(tool), place.Folder, ports.PersonalRoleToolCall{ToolName: tool.Name})
		if ctx.Err() != nil {
			t.Fatalf("the call of %s ended the turn: %v", tool.Name, context.Cause(ctx))
		}
		return result, runner, err
	}
	inFolder := withHelperPlace(t.Context(), place)
	if result, runner, err := run(inFolder, own); err != nil || !result.Allowed || runner.skillCalls != 1 || runner.scopedCalls != 0 || runner.folder != place.Folder {
		t.Fatalf("the role's own command: %+v %v; runner %+v", result, err, runner)
	}
	if result, runner, err := run(t.Context(), own); err != nil || result.Code != "tool_refused" || runner.skillCalls != 0 || runner.scopedCalls != 0 {
		t.Fatalf("the role's own command without a folder: %+v %v; runner %+v", result, err, runner)
	}
	if _, runner, err := run(inFolder, desktop); err != nil || runner.skillCalls != 0 || runner.scopedCalls != 1 {
		t.Fatalf("a desktop command of Breans left its scope: %v; runner %+v", err, runner)
	}
}
