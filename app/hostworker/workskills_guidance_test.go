package hostworker_test

import (
	"strings"
	"sync"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

func TestWorkGuidanceReachesTheParticipantWithRoleTools(t *testing.T) {
	var turn ports.Turn
	exec := imageCLI{cli: &cli{l: &link{}, digest: "d1"}, mu: &sync.Mutex{}, turn: &turn}
	w, _ := imageWorker(t, exec, false, false, &keptJournal{memoryJournal: journal(t)})
	w.Handle(t.Context(), workEnvelope(workskillv1.SkillNamesV2()))
	for _, expected := range []string{"understanding in work_prepare", "person's language", "inbox task", "ask with options", "work_condition", "work_send", "same task", "phase=start"} {
		if !strings.Contains(turn.SystemPrompt, expected) {
			t.Errorf("Work participant guidance is missing %q", expected)
		}
	}
}
