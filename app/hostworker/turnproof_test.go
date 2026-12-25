package hostworker_test

import (
	"context"
	"sync"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// markingJournal is a journal that keeps the turn marks it is given.
type markingJournal struct {
	taskJournal
	mu    sync.Mutex
	marks []string
}

func (j *markingJournal) MarkTurn(_ context.Context, id string, _ int64, _ string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.marks = append(j.marks, id)
	return nil
}

func (*markingJournal) ProvableTurns(context.Context) ([]ports.ProvableTurn, error) { return nil, nil }
func (*markingJournal) TurnGone(context.Context, string, int64) error               { return nil }

// IMPL-059 B7: the model call of an instrumental task goes through the CLI too, but it is not
// the attempt's own turn run: it gets no launcher turn id and no hook, and the journal marks
// nothing, so a restart never proves it (it is dispatch_interrupted as before).
func TestInstrumentalTaskModelCallNeverGetsALauncherTurn(t *testing.T) {
	t.Parallel()
	journal := &markingJournal{}
	w, _, cli, _, env := taskWorkerWithJournal(t, "fake", "fake", journal)
	w.Handle(context.Background(), env)
	if len(cli.turns) != 1 {
		t.Fatalf("model turns %d, want 1", len(cli.turns))
	}
	if turn := cli.turns[0]; turn.LauncherTurn != "" || turn.Assembled != nil {
		t.Fatalf("an instrumental task's model call carries a launcher turn: %q", turn.LauncherTurn)
	}
	journal.mu.Lock()
	defer journal.mu.Unlock()
	if len(journal.marks) != 0 {
		t.Fatalf("the journal marked %v; an instrumental task is never provable", journal.marks)
	}
}
