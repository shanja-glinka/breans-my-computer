package roletoolrun

import (
	"context"
	"slices"
	"testing"

	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// TestOnlyAHelperOfAPersonalConversationIsMarked is D-223 item 6: the mark without which the program of a page, a file or a notice
// refuses is given to the command of a helper with a working folder, and to no run of a Work, of a role or of another command.
func TestOnlyAHelperOfAPersonalConversationIsMarked(t *testing.T) {
	marked := func(ctx context.Context) bool {
		ctx = workruntime.WithToolPlace(ctx, workruntime.ToolPlace{Folder: "/w", Mode: workbridgev1.WorkspaceWrite})
		return slices.Contains(toolEnv(ctx), roletoolexec.EnvPersonal+"=task-1")
	}
	helper := &orchv1.LoopParent{TaskID: "task-1", Workspace: true}
	for name, c := range map[string]struct {
		command         string
		parent          *orchv1.LoopParent
		marked, refused bool
	}{
		"a page of a helper":         {"workcore page read {url}", helper, true, false},
		"a note of a helper":         {"workcore note create {title} {text}", helper, true, false},
		"a file of a helper":         {"workcore file read {folder} {path}", helper, true, false},
		"a notice of a helper":       {"workcore notify show {text}", helper, true, false},
		"a helper without a folder":  {"workcore page read {url}", &orchv1.LoopParent{TaskID: "task-1"}, false, true},
		"no helper":                  {"workcore file list", nil, false, true},
		"another command":            {"workcore doc read {path}", helper, false, false},
		"a meeting without its base": {"workcore meeting list", helper, false, true},
	} {
		ctx, refusal := BindSkillCall(context.Background(), c.command, c.parent)
		if marked(ctx) != c.marked || (refusal != "") != c.refused {
			t.Errorf("%s: marked %v, refusal %q", name, marked(ctx), refusal)
		}
	}
	if marked(context.Background()) {
		t.Error("a run of a role is marked")
	}
}
