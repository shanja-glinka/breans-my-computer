package claudesession

import (
	"slices"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestAssistantV1DisablesClaudeAutoCompactionOnStartAndResume(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	spec := ports.ThreadSpec{Cwd: h.cwd, Config: map[string]any{"disable_auto_compact": true}}
	id, err := h.srv.StartThread(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.runner.process(t, 0).Env; !slices.Contains(got, "DISABLE_AUTO_COMPACT=1") {
		t.Fatal("V1 start did not disable native auto-compaction")
	}
	resumed := "a03e103c-8e55-465d-bbb0-d2aa56eb28bc"
	h.writeReadyJournal(resumed, "")
	if err := h.srv.ResumeThread(t.Context(), resumed, spec); err != nil {
		t.Fatal(err)
	}
	if got := h.runner.process(t, 1).Env; !slices.Contains(got, "DISABLE_AUTO_COMPACT=1") {
		t.Fatal("V1 resume did not disable native auto-compaction")
	}
	if id == "" {
		t.Fatal("missing initial thread")
	}
}
