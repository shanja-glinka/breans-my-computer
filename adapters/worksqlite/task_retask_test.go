package worksqlite_test

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestRetaskRewritesTheGoalInTheStoreAndTheJournal (IMPL-070, D-126): the owner rewrites the goal of a queued task that nobody
// started. The new goal is stored (a reload shows it), and the event item_retasked carries it for Core, which holds the first goal
// of a task until an event brings another; every other column of the item stays.
func TestRetaskRewritesTheGoalInTheStoreAndTheJournal(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	defer closeStore(t, store)
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(queuedState(), queuedEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	before := queuedItem(t, loaded)
	next, evs, outs, err := loaded.Retask(work.RetaskInput{
		CommandRef: "cmd-2", Origin: threadcore.OriginHuman, ItemID: queuedItemID, Goal: "a better goal", ExpectedRevision: before.Revision, ActorID: "owner",
	})
	if err != nil {
		t.Fatalf("retask: %v", err)
	}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(next, evs, outs)); err != nil {
		t.Fatalf("apply the rewrite: %v", err)
	}
	again, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	got := queuedItem(t, again)
	if got.Goal != "a better goal" || got.Revision != before.Revision+1 || got.QueueRole != "builder" || got.QueuedAtMs != before.QueuedAtMs || got.State != before.State {
		t.Fatalf("item after the rewrite = %+v, was %+v", got, before)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM item_goals WHERE item_id = 'q1' AND goal = 'a better goal'"); n != 1 {
		t.Fatalf("%d goal rows hold the new goal, want one", n)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM events WHERE kind = 'item_retasked' AND item_id = 'q1' AND payload LIKE '%a better goal%'"); n != 1 {
		t.Fatalf("%d item_retasked events carry the new goal, want one", n)
	}
	// An event that changes the item and not its goal does not carry the goal again.
	if n := countRows(t, dir, "SELECT COUNT(*) FROM events WHERE kind <> 'item_retasked' AND payload LIKE '%a better goal%'"); n != 0 {
		t.Fatalf("%d other events carry the new goal", n)
	}
}

// TestAGoalThatChangesWithoutANewRevisionIsStillRefused: only a rewrite that moves the revision of the item changes a goal.
func TestAGoalThatChangesWithoutANewRevisionIsStillRefused(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(queuedState(), queuedEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range loaded.Items {
		if loaded.Items[i].ID == queuedItemID {
			loaded.Items[i].Goal = "sneaked in"
		}
	}
	loaded.NextSeq++
	events := []work.Event{{Seq: loaded.NextSeq - 1, Kind: work.EventItemRetasked, ItemID: queuedItemID, CommandRef: "cmd-2", Origin: threadcore.OriginHuman}}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(loaded, events, nil)); err == nil {
		t.Fatal("a goal changed without a new revision was accepted")
	}
}
