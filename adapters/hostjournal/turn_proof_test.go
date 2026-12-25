package hostjournal_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
)

func openJournal(t *testing.T, root string) *hostjournal.Journal {
	t.Helper()
	j, err := hostjournal.New(root)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// started leaves the attempt as a crashed host would: begun and dispatched.
func started(t *testing.T, j *hostjournal.Journal, id string, fence int64) {
	t.Helper()
	ctx := context.Background()
	if ok, err := j.Begin(ctx, id, fence); !ok || err != nil {
		t.Fatalf("begin %v %v", ok, err)
	}
	if err := j.Dispatch(ctx, id, fence); err != nil {
		t.Fatal(err)
	}
}

// IMPL-059 B7: a started record is provable only once its model run is marked; the mark
// names the launcher turn derived from the attempt, never a stored value.
func TestOnlyAMarkedStartedRecordIsProvable(t *testing.T) {
	ctx := context.Background()
	j := openJournal(t, t.TempDir())
	t.Cleanup(func() { _ = j.Close() })
	if ok, err := j.Begin(ctx, "prepared", 1); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := j.MarkTurn(ctx, "prepared", 1, "host-codex"); err == nil {
		t.Fatal("a turn was marked before the dispatch marker")
	}
	started(t, j, "old-scheme", 2)
	started(t, j, "marked", 3)
	if err := j.MarkTurn(ctx, "marked", 3, "host-codex"); err != nil {
		t.Fatal(err)
	}
	got, err := j.ProvableTurns(ctx)
	want := ports.ProvableTurn{AttemptID: "marked", Fence: 3, PrincipalID: "host-codex", Turn: orch.LauncherTurn("marked", 3)}
	if err != nil || len(got) != 1 || got[0] != want {
		t.Fatalf("provable = %+v, %v; want only %+v", got, err, want)
	}
}

// A final receipt of the attempt is delivered, not overridden: no proof, no process_gone.
func TestAFinalReceiptIsNeverProvenOver(t *testing.T) {
	ctx := context.Background()
	j := openJournal(t, t.TempDir())
	t.Cleanup(func() { _ = j.Close() })
	started(t, j, "done", 1)
	if err := j.MarkTurn(ctx, "done", 1, "host-codex"); err != nil {
		t.Fatal(err)
	}
	result := orch.Receipt{AttemptID: "done", Fence: 1, Kind: orch.ReceiptResult, Seq: 1, Body: []byte(`{"output":{}}`)}
	if err := j.Put(ctx, result); err != nil {
		t.Fatal(err)
	}
	if got, err := j.ProvableTurns(ctx); err != nil || len(got) != 0 {
		t.Fatalf("an attempt with a result is provable: %+v, %v", got, err)
	}
	if err := j.TurnGone(ctx, "done", 1); !errors.Is(err, ports.ErrTurnNotProvable) {
		t.Fatalf("process_gone over a result: %v", err)
	}
	if err := j.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := j.Pending(ctx)
	if err != nil || len(pending) != 1 || pending[0].Kind != orch.ReceiptResult {
		t.Fatalf("pending %+v, %v; want the result alone", pending, err)
	}
	// A mark that arrives after the final receipt is refused too.
	started(t, j, "late-mark", 2)
	if err := j.Put(ctx, orch.Receipt{AttemptID: "late-mark", Fence: 2, Kind: orch.ReceiptError, Seq: 1, Body: []byte(`{"code":"executor_error"}`)}); err != nil {
		t.Fatal(err)
	}
	if err := j.MarkTurn(ctx, "late-mark", 2, "host-codex"); !errors.Is(err, orch.ErrStaleFence) {
		t.Fatalf("mark after an error receipt: %v", err)
	}
}

// After Recover the worker serves, and a marked attempt without the interrupted receipt may be
// running in this process: it is neither listed nor provable. Before Recover the same record
// belongs to a dead attempt and is.
func TestAnAttemptRunningInThisProcessIsNeverProven(t *testing.T) {
	ctx := context.Background()
	j := openJournal(t, t.TempDir())
	t.Cleanup(func() { _ = j.Close() })
	started(t, j, "dead", 1)
	if err := j.MarkTurn(ctx, "dead", 1, "host-codex"); err != nil {
		t.Fatal(err)
	}
	if got, err := j.ProvableTurns(ctx); err != nil || len(got) != 1 {
		t.Fatalf("before recover: %+v, %v", got, err)
	}
	if err := j.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	started(t, j, "running", 2)
	if err := j.MarkTurn(ctx, "running", 2, "host-codex"); err != nil {
		t.Fatal(err)
	}
	got, err := j.ProvableTurns(ctx)
	if err != nil || len(got) != 1 || got[0].AttemptID != "dead" {
		t.Fatalf("after recover only the interrupted record is provable: %+v, %v", got, err)
	}
	if err := j.TurnGone(ctx, "running", 2); !errors.Is(err, ports.ErrTurnNotProvable) {
		t.Fatalf("a running attempt was proven: %v", err)
	}
}

// Startup order: the unsealed v1 record is proven before Recover, and Recover then finds it
// sealed by process_gone; no dispatch_interrupted is added.
func TestProvenBeforeRecoverYieldsProcessGoneInsteadOfDispatchInterrupted(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	j := openJournal(t, root)
	started(t, j, "a", 1)
	if err := j.MarkTurn(ctx, "a", 1, "host-codex"); err != nil {
		t.Fatal(err)
	}
	usage := orch.Receipt{AttemptID: "a", Fence: 1, Kind: orch.ReceiptUsage, Seq: 1, Body: []byte(`{"complete":false}`)}
	if err := j.Put(ctx, usage); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = openJournal(t, root)
	t.Cleanup(func() { _ = j.Close() })
	turns, err := j.ProvableTurns(ctx)
	if err != nil || len(turns) != 1 {
		t.Fatalf("provable %+v, %v", turns, err)
	}
	if err := j.TurnGone(ctx, turns[0].AttemptID, turns[0].Fence); err != nil {
		t.Fatal(err)
	}
	if err := j.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := j.Pending(ctx)
	if err != nil || len(pending) != 2 || pending[0].Kind != orch.ReceiptUsage || pending[1].Kind != orch.ReceiptError || pending[1].Seq != 2 || !strings.Contains(string(pending[1].Body), `"process_gone"`) {
		t.Fatalf("pending %+v, %v; want usage then process_gone seq 2", pending, err)
	}
	if got, _ := j.ProvableTurns(ctx); len(got) != 0 {
		t.Fatalf("a proven record is provable again: %+v", got)
	}
	if err := j.TurnGone(ctx, "a", 1); !errors.Is(err, ports.ErrTurnNotProvable) {
		t.Fatalf("a second proof: %v", err)
	}
}

// An unproven v1 record is closed as dispatch_interrupted with the proof pending; the host
// repeats the proof later and adds process_gone after it (next seq), once, across restarts.
func TestUnprovenRecordKeepsTheProofPendingBehindDispatchInterrupted(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	j := openJournal(t, root)
	started(t, j, "a", 5)
	if err := j.MarkTurn(ctx, "a", 5, "host-claude"); err != nil {
		t.Fatal(err)
	}
	started(t, j, "old", 6) // no mark: an old scheme, an instrumental task or a lost journal
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = openJournal(t, root)
	if err := j.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := j.Pending(ctx)
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending %+v, %v", pending, err)
	}
	for _, r := range pending {
		if r.Kind != orch.ReceiptError || !strings.Contains(string(r.Body), `"dispatch_interrupted"`) {
			t.Fatalf("recover wrote %+v", r)
		}
	}
	turns, err := j.ProvableTurns(ctx)
	if err != nil || len(turns) != 1 || turns[0].AttemptID != "a" {
		t.Fatalf("only the marked record keeps its proof pending: %+v, %v", turns, err)
	}
	if err := j.TurnGone(ctx, "old", 6); !errors.Is(err, ports.ErrTurnNotProvable) {
		t.Fatalf("an old-scheme record was proven: %v", err)
	}
	// The pending mark survives a restart, and Recover does not add a second interrupted receipt.
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = openJournal(t, root)
	t.Cleanup(func() { _ = j.Close() })
	if err := j.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := j.TurnGone(ctx, "a", 5); err != nil {
		t.Fatal(err)
	}
	if err := j.TurnGone(ctx, "a", 5); !errors.Is(err, ports.ErrTurnNotProvable) {
		t.Fatalf("process_gone added twice: %v", err)
	}
	pending, err = j.Pending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var own []orch.Receipt
	for _, r := range pending {
		if r.AttemptID == "a" {
			own = append(own, r)
		}
	}
	if len(own) != 2 || own[0].Seq != 1 || own[1].Seq != 2 || !strings.Contains(string(own[1].Body), `"process_gone"`) {
		t.Fatalf("receipts of the proven attempt: %+v, want dispatch_interrupted seq 1 then process_gone seq 2", own)
	}
}
