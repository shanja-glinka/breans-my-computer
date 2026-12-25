package workruntime

import (
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestTheNoteOfARoleNamesEveryToolAndItsAllowance(t *testing.T) {
	text := roleToolsText([]workstate.StoredTool{
		{State: workstate.ToolAllowed, Tool: workrole.Tool{
			Name: "read_pod_logs", Purpose: "Shows the log of a pod.", WhenToUse: "After a rollout.",
			Arguments: []workrole.ToolArgument{{Name: "pod", Description: "pod name", Required: true}, {Name: "lines", Description: "how many"}},
		}},
		{State: workstate.ToolAllowed, Tool: workrole.Tool{Name: "roll_out_image", Purpose: "Sets an image.", WhenToUse: "When told.", ChangesState: true}},
		{State: workstate.ToolRefused, Tool: workrole.Tool{Name: "drop_db", Purpose: "p", WhenToUse: "w", ChangesState: true}},
	})
	for _, want := range []string{
		"- read_pod_logs (reads only; allowed)", "- pod (required): pod name", "- lines (optional): how many",
		"- roll_out_image (changes state; allowed)", "Arguments: none",
		"- drop_db (changes state; refused by the owner: it does not run)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the note lacks %q:\n%s", want, text)
		}
	}
	var none *RoleToolNotes
	if got := none.RoleToolNotes(t.Context(), work.State{}); got != nil {
		t.Fatalf("a reader without a store wrote %v", got)
	}
}
