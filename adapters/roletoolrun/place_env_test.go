package roletoolrun_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolrun"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// printenvTool prints a variable with a program that is not the program of the computer: it never learns the place.
func printenvTool() workrole.Tool {
	return workrole.Tool{
		Name: "show_env", Purpose: "Print a variable.", WhenToUse: "When a variable must be shown.", Command: "/usr/bin/printenv {name}",
		Arguments: []workrole.ToolArgument{{Name: "name", Description: "The variable.", Required: true}},
	}
}

// selfEnvTool prints a variable as "workcore doc" does: the stub of selfProgramStub stands for the program of the computer.
func selfEnvTool() workrole.Tool {
	return workrole.Tool{
		Name: "self_env", Purpose: "Print a variable as the program of the computer.", WhenToUse: "When a variable must be shown.", Command: "workcore doc env {name}",
		Arguments: []workrole.ToolArgument{{Name: "name", Description: "The variable.", Required: true}},
	}
}

// selfProgramStub puts beside the test binary the program "workcore" the executor starts for the first word workcore (D-179
// item 2): a script that prints the variable its third argument names. The file is removed when the test ends.
func selfProgramStub(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(filepath.Dir(exe), roletoolexec.SelfProgram)
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintenv \"$3\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(stub) }) // the stub this test wrote
}

// TestEveryRunOfARoleToolIsToldItsPlace is D-179 item 3 at the executor: a run of "workcore doc" carries the place of the work in
// its environment, and a run with no place (a personal role, a check) is told no folder, so the program of the computer reads and
// writes nothing; a value inherited from the computer does not leak into the run. Any other program of a role gets none of these
// names, neither the place nor an inherited value (the review r4, finding 11).
func TestEveryRunOfARoleToolIsToldItsPlace(t *testing.T) {
	selfProgramStub(t)
	t.Setenv(roletoolexec.EnvFolderMode, "write")
	t.Setenv(roletoolexec.EnvWorkFolder, "/inherited")
	t.Setenv(roletoolexec.EnvTurnDir, "/inherited-turn")
	ctx := workruntime.WithToolPlace(context.Background(), workruntime.ToolPlace{Folder: "/work/folder", Mode: "read", TurnDir: "/s/tools"})
	for name, want := range map[string]string{roletoolexec.EnvFolderMode: "read", roletoolexec.EnvWorkFolder: "/work/folder", roletoolexec.EnvTurnDir: "/s/tools"} {
		res, err := roletoolrun.Executor{}.Run(ctx, t.TempDir(), selfEnvTool(), map[string]string{"name": name}, 10*time.Second)
		if err != nil || strings.TrimSpace(res.Output) != want {
			t.Fatalf("%s: %+v %v", name, res, err)
		}
		other, err := roletoolrun.Executor{}.Run(ctx, t.TempDir(), printenvTool(), map[string]string{"name": name}, 10*time.Second)
		if err != nil || other.ExitCode == 0 || strings.TrimSpace(other.Output) != "" {
			t.Fatalf("another program learned %s: %+v %v", name, other, err)
		}
	}
	for name, want := range map[string]string{roletoolexec.EnvFolderMode: "none", roletoolexec.EnvWorkFolder: "", roletoolexec.EnvTurnDir: ""} {
		res, err := roletoolrun.Executor{}.Run(context.Background(), t.TempDir(), selfEnvTool(), map[string]string{"name": name}, 10*time.Second)
		if err != nil || strings.TrimSpace(res.Output) != want {
			t.Fatalf("no place, %s: %+v %v", name, res, err)
		}
	}
}

// TestTheWordWorkcoreRunsOnlyTheDocCommand is finding 2 at the executor: a command of a role that names another subcommand of the
// program of the computer, or none, is refused before anything starts, with an error the work core tells the agent.
func TestTheWordWorkcoreRunsOnlyTheDocCommand(t *testing.T) {
	selfProgramStub(t)
	for _, command := range []string{"workcore tools allow {name}", "workcore send {name}", "workcore"} {
		tool := selfEnvTool()
		tool.Command = command
		values := map[string]string{"name": "x"}
		if !strings.Contains(command, "{name}") {
			tool.Arguments = nil
			values = nil
		}
		if _, err := (roletoolrun.Executor{}).Run(context.Background(), t.TempDir(), tool, values, 10*time.Second); !errors.Is(err, workruntime.ErrToolCommand) {
			t.Errorf("%q: %v", command, err)
		}
	}
}

// TestAWorkWithoutAFolderToldNoneThroughTheWholeCall runs the call of work_tool of a work with no folder end to end: the
// program learns mode none.
func TestAWorkWithoutAFolderToldNoneThroughTheWholeCall(t *testing.T) {
	r := newToolRig(t)
	selfProgramStub(t)
	lead := r.attempt(t, "lead", "ex-env")
	refused := selfEnvTool()
	refused.Name, refused.Command = "admin", "workcore tools allow {name}"
	if err := r.store.ReplaceRoleTools(context.Background(), workID, map[string][]workrole.Tool{"member": {selfEnvTool(), refused}}); err != nil {
		t.Fatal(err)
	}
	got := r.call(t, lead, "self_env", map[string]string{"name": roletoolexec.EnvFolderMode})
	if o := outcome(t, got); got.Status != workskillv1.StatusApplied || strings.TrimSpace(o.Output) != "none" {
		t.Fatalf("%+v %+v", got, o)
	}
	// Another subcommand of the program of the computer is refused with its reason (finding 2).
	got = r.call(t, lead, "admin", map[string]string{"name": "x"})
	if got.Status != workskillv1.StatusRefused || got.Code != workskillv1.CodeToolUnavailable || !strings.Contains(got.Message, "only as \"workcore doc\"") {
		t.Fatalf("workcore tools allow: %+v", got)
	}
}

// TestTheAreaOfTheTurnReachesTheToolThroughTheWholeCall is D-179 item 3 end to end on the private socket: the area of the turn the
// host sends with a call of work_tool reaches the program in its environment, in the form the host wrote; an area the work core
// cannot accept (the root, a directory others may write, a file) reaches it as no area, and the tool still runs.
func TestTheAreaOfTheTurnReachesTheToolThroughTheWholeCall(t *testing.T) {
	r := newToolRig(t)
	selfProgramStub(t)
	lead := r.attempt(t, "lead", "ex-turn")
	if err := r.store.ReplaceRoleTools(context.Background(), workID, map[string][]workrole.Tool{"member": {selfEnvTool()}}); err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(t.TempDir(), "sessions", "a-1", "tools")
	shared := filepath.Join(t.TempDir(), "shared")
	for _, d := range []string{session, shared} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	afile := filepath.Join(session, "a.docx")
	if err := os.WriteFile(afile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for given, want := range map[string]string{session: session, "/": "", shared: "", afile: "", "": ""} {
		got, err := r.client.ParticipantTool(context.Background(), lead, workskillv1.ToolCall{Name: "self_env", Arguments: map[string]string{"name": roletoolexec.EnvTurnDir}, TurnDir: given})
		if err != nil {
			t.Fatalf("%q: %v", given, err)
		}
		if o := outcome(t, got); got.Status != workskillv1.StatusApplied || strings.TrimSpace(o.Output) != want {
			t.Fatalf("%q: %+v %+v", given, got, o)
		}
	}
}

// TestARoleWithoutAFolderIsToldTheAreaOfItsTurn is O3 of 25 November at the executor: a role of a work without a folder is told mode
// none and the area of its turn together, so "workcore doc" reads the attached files there and creates its files there and nowhere
// else (cmd/workcore: TestADocRoleWithoutAFolderWorksInTheAreaOfItsTurn); the folder is never named.
func TestARoleWithoutAFolderIsToldTheAreaOfItsTurn(t *testing.T) {
	r := newToolRig(t)
	selfProgramStub(t)
	lead := r.attempt(t, "lead", "ex-none-area")
	if err := r.store.ReplaceRoleTools(context.Background(), workID, map[string][]workrole.Tool{"member": {selfEnvTool()}}); err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(t.TempDir(), "sessions", "a-2", "tools")
	if err := os.MkdirAll(filepath.Join(session, "attachments"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{roletoolexec.EnvFolderMode: "none", roletoolexec.EnvTurnDir: session, roletoolexec.EnvWorkFolder: ""} {
		got, err := r.client.ParticipantTool(context.Background(), lead, workskillv1.ToolCall{Name: "self_env", Arguments: map[string]string{"name": name}, TurnDir: session})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if o := outcome(t, got); got.Status != workskillv1.StatusApplied || strings.TrimSpace(o.Output) != want {
			t.Fatalf("%s: %+v %+v, want %q", name, got, o, want)
		}
	}
}
