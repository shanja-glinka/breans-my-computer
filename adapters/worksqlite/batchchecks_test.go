package worksqlite_test

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The held review of a part of a batch with checks (IMPL-072 A7.1) survives the local store and its release is written: a reload
// that lost the hold would never open the review, and one that kept a released hold would open it twice.
func TestAHeldReviewSurvivesAReopen(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := queuedState()
	want.Items[len(want.Items)-1].ReviewHeld = "r-held"
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, queuedEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.Items[len(loaded.Items)-1].ReviewHeld; got != "r-held" {
		t.Fatalf("held review after a reopen = %q", got)
	}
	released := loaded
	released.Items = append([]work.Item(nil), loaded.Items...)
	released.Items[len(released.Items)-1].ReviewHeld = ""
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(released, nil, nil)); err != nil {
		t.Fatalf("apply the release: %v", err)
	}
	closeStore(t, store)
	if n := countRows(t, dir, `SELECT COUNT(*) FROM items WHERE review_held != ''`); n != 0 {
		t.Fatalf("%d items still hold a review after the release", n)
	}
}

// Every run of the checks of a batch keeps a record of its own (IMPL-072 A7.1): two runs on one version are two records, so the
// bound of the runs in an hour is counted after a restart, and a record without the number of its run is refused.
func TestEveryRunOfABatchKeepsItsRecord(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	defer closeStore(t, store)
	run := workstate.BatchCheck{WorkID: workID, BatchID: "k1@4", Digest: "d1", State: work.BatchStale, StartedAtMs: 10, Run: 1}
	if err := store.PutBatchCheck(ctx, run); err != nil {
		t.Fatal(err)
	}
	run.Run, run.StartedAtMs, run.State = 2, 20, workstate.BatchRunning
	if err := store.PutBatchCheck(ctx, run); err != nil {
		t.Fatal(err)
	}
	run.State = work.BatchPassed
	if err := store.PutBatchCheck(ctx, run); err != nil {
		t.Fatal(err)
	}
	recs, err := store.BatchChecks(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].Run != 1 || recs[0].State != work.BatchStale || recs[1].Run != 2 || recs[1].State != work.BatchPassed {
		t.Fatalf("records = %+v", recs)
	}
	run.Run = 0
	if err := store.PutBatchCheck(ctx, run); err == nil {
		t.Fatal("a record without the number of its run was stored")
	}
}
