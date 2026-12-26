package roletoolrun

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// A Work that began before the guard keeps the commands of its roles, and the ones Breans wrote for the project go behind the guard all the
// same (F02). The same words of another author, and other words, run as they are written.
func TestTheOlderProjectCommandsOfBreansGoBehindTheGuard(t *testing.T) {
	for _, c := range []struct {
		name, command string
		want          []string
	}{
		{"npm_install_locked", "npm ci", []string{"workcore", "project", "prepare"}},
		{"npm_run", "npm run {script}", []string{"workcore", "project", "run", "{script}"}},
		{"project_setup", "sh setup.sh", []string{"workcore", "project", "prepare", "setup.sh"}},
		{"project_check", "sh check.sh", []string{"workcore", "project", "check"}},
		{"project_check", "sh check.sh --all", nil},
		{"my_check", "sh check.sh", nil},
		{"npm_run", "npm ci", nil},
	} {
		tool := workrole.Tool{Name: c.name, Command: c.command}
		template, err := tool.Argv()
		if err != nil {
			t.Fatal(err)
		}
		if argv, ok := roletoolexec.ProjectCommand(c.name, template); ok != (c.want != nil) || !slices.Equal(argv, c.want) || (Executor{}).RunsProject(tool) != ok {
			t.Errorf("%s %q: %q %v", c.name, c.command, argv, ok)
		}
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "check.sh"), []byte("echo ran > ran.txt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ran := func(ctx context.Context, name string) bool {
		t.Helper()
		_, _ = Executor{}.Run(ctx, dir, workrole.Tool{Name: name, Command: "sh check.sh"}, nil, 10*time.Second)
		err := os.Remove(filepath.Join(dir, "ran.txt"))
		return err == nil
	}
	place := workruntime.WithToolPlace(t.Context(), workruntime.ToolPlace{Folder: dir, Mode: workbridgev1.WorkspaceRead})
	inWork := workruntime.WithMeetingBasis(place, workruntime.MeetingBasis{Scope: "work:w1"})
	if ran(inWork, "project_check") {
		t.Error("the check of a Work ran with the hands of the owner")
	}
	if !ran(inWork, "my_check") || !ran(place, "project_check") {
		t.Error("a command that is not of a project of Breans did not run as it is written")
	}
}
