package hostworker_test

import (
	"context"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// A CLI that changed under a running host (the own copy replaced the owner's CLI, D-181) costs the first turn a refusal, and the
// host holds the new binary by then: the next turn runs on it, it is not refused again and again until the next registration.
func TestChangedBinaryRefusesOneTurnAndTheNextRuns(t *testing.T) {
	t.Parallel()
	l := &link{}
	c := &cli{l: l, digest: "owners-cli"}
	w := worker(t, l, c)
	c.digest = "own-copy"

	first := envelope()
	w.Handle(context.Background(), first)
	// The changed inventory was announced as a new generation of the host; the turns that follow carry it.
	l.mu.Lock()
	generation := l.registrations[len(l.registrations)-1].Generation
	l.mu.Unlock()
	second := envelope()
	second.AttemptID, second.Permit.AttemptID, second.HostGeneration = "a2", "a2", generation
	w.Handle(context.Background(), second)
	third := envelope()
	third.AttemptID, third.Permit.AttemptID, third.HostGeneration = "a3", "a3", generation
	w.Handle(context.Background(), third)

	l.mu.Lock()
	defer l.mu.Unlock()
	noSend, results := 0, 0
	for _, r := range l.receipts {
		switch r.Kind {
		case orch.ReceiptNoSend:
			noSend++
		case orch.ReceiptResult:
			results++
		}
	}
	if noSend != 1 || results != 2 {
		t.Fatalf("refused %d, completed %d; want one refusal, then the turns run (calls %v, receipts %+v)", noSend, results, l.calls, l.receipts)
	}
	last := l.registrations[len(l.registrations)-1]
	if len(last.Executors) != 1 || last.Executors[0].BinaryDigest != "own-copy" {
		t.Fatalf("the changed binary was not announced: %+v", last.Executors)
	}
}
