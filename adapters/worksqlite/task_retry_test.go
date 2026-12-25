package worksqlite_test

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheMarksOfARepeatedTaskAreKept (IMPL-119): the border between the series of attempts and the one retry of the cooperator survive a reload,
// and the journal carries the retry as an event of its own.
func TestTheMarksOfARepeatedTaskAreKept(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	defer closeStore(t, store)
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(queuedState(), queuedEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	next, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	it := &next.Items[len(next.Items)-1]
	if it.RetriedGeneration != 0 || it.CooperatorRetried {
		t.Fatalf("a task that was never repeated = %+v", it)
	}
	it.Revision++
	it.Generation, it.RetriedGeneration, it.RetriedSeq, it.CooperatorRetried = 3, 3, next.NextSeq, true
	event := work.Event{Seq: next.NextSeq, Kind: work.EventItemRetried, ItemID: it.ID, CommandRef: "cmd-2", Origin: threadcore.OriginHuman}
	next.NextSeq++
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(next, []work.Event{event}, nil)); err != nil {
		t.Fatalf("apply the retry: %v", err)
	}
	again, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if got := queuedItem(t, again); got.RetriedGeneration != 3 || got.RetriedSeq != event.Seq || !got.CooperatorRetried {
		t.Fatalf("after the reload %+v", got)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM events WHERE kind = 'item_retried' AND item_id = 'q1'"); n != 1 {
		t.Fatalf("%d events of the retry, want one", n)
	}
}
