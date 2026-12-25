package hostworker

import (
	"context"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

type bindingRunner struct {
	*skillRunnerStub
	refusal string
	parent  *orchv1.LoopParent
}

func (r *bindingRunner) BindSkillCall(ctx context.Context, _ string, parent *orchv1.LoopParent) (bound context.Context, refusal string) {
	r.parent = parent
	return ctx, r.refusal
}

// TestASkillCommandIsBoundToItsFrozenHelperBeforeItRuns is IMPL-117 item 5: the runner gets the provenance the server froze
// and its refusal keeps the command from running.
func TestASkillCommandIsBoundToItsFrozenHelperBeforeItRuns(t *testing.T) {
	tool := orchv1.PersonalRoleTool{
		Name: "meeting_list", Purpose: "p", WhenToUse: "w", Command: "workcore meeting list",
		SkillRef: "skill:0b1c2d3e-0000-4000-8000-000000000001",
	}
	place := helperPlace{Folder: "/state/sessions/a/files", TurnDir: "/state/sessions/a/tools"}
	for name, c := range map[string]struct {
		refusal string
		runs    int
	}{"bound": {"", 1}, "refused": {"update the program", 0}} {
		env := helperSkillEnvelope(tool)
		runner := &bindingRunner{skillRunnerStub: &skillRunnerStub{personalRoleRunnerStub: &personalRoleRunnerStub{}}, refusal: c.refusal}
		w := &Worker{cfg: Config{HostID: "owner-host", PersonalRoleRunner: runner}}
		ctx, cancel := context.WithCancelCause(t.Context())
		result, err := w.callPersonalRoleTool(withHelperPlace(ctx, place), cancel, &personalRoleLinkStub{allowed: true}, env, place.Folder,
			ports.PersonalRoleToolCall{ToolName: "meeting_list"})
		cancel(nil)
		if err != nil || runner.skillCalls != c.runs || runner.parent != env.Payload.LoopParent ||
			(c.refusal != "" && result.Message != c.refusal) {
			t.Fatalf("%s: %+v %v, runs %d", name, result, err, runner.skillCalls)
		}
	}
}
