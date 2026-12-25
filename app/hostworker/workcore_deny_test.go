package hostworker

import (
	"path/filepath"
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestEveryTurnDeniesTheWorkCoreDirectory checks that a provider turn of this host names the data directory of
// the local Work core in ToolDenyPaths, and that a host without a core adds no deny path (IMPL-067 B3).
func TestEveryTurnDeniesTheWorkCoreDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "workcore")
	w := &Worker{cfg: Config{StateRoot: t.TempDir(), WorkCoreDir: dir}}
	turn, err := w.turn(ports.Envelope{AttemptID: "attempt-1"})
	if err != nil {
		t.Fatalf("turn: %v", err)
	}
	if !slices.Contains(turn.ToolDenyPaths, dir) {
		t.Fatalf("tool deny paths %v do not name the work core directory %q", turn.ToolDenyPaths, dir)
	}
	if got := w.denyPaths(); !slices.Equal(got, []string{dir}) {
		t.Fatalf("deny paths %v, want only the work core directory", got)
	}

	plain := &Worker{cfg: Config{StateRoot: t.TempDir()}}
	turn, err = plain.turn(ports.Envelope{AttemptID: "attempt-2"})
	if err != nil {
		t.Fatalf("turn without a core: %v", err)
	}
	if len(turn.ToolDenyPaths) != 0 {
		t.Fatalf("a host without a work core denies %v", turn.ToolDenyPaths)
	}
}
