package worksqlite_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestEventsCursorAndReviewOfTheCooperatorRoundTrip (IMPL-067 F-024, migration 12): the last event of a range an attempt of
// the ambient listed, the review item of the cooperator and the review of the episode in its progress are stored and loaded
// as they were written, survive a restart, and a change of only the review is stored.
func TestEventsCursorAndReviewOfTheCooperatorRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := sampleState()
	want.Attempts[1].Snapshot = work.Snapshot{ConfigRevision: "rev-7", Schema: true, Context: "layer", SchemaKind: work.SchemaKindAmbient1, EventsUpTo: 64}
	want.Items[1].Kind = work.ItemKindCoopReview
	want.Progress = &work.CoopProgress{Idle: 2, Paused: true, LastAttempt: "a3", MovedSeq: 4, ReviewItem: "review:9", ReviewPrep: "review-prep:7"}
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil || !reflect.DeepEqual(loaded, want) {
		t.Fatalf("load returned %+v (%v), want %+v", loaded, err, want)
	}

	escalated := loaded
	p := *loaded.Progress
	p.Escalated = true
	escalated.Progress = &p
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(escalated, nil, nil)); err != nil {
		t.Fatal(err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	got, err := store.Load(ctx, workID)
	if err != nil || !reflect.DeepEqual(got.Progress, escalated.Progress) || got.Attempts[1].Snapshot.EventsUpTo != 64 || got.Items[1].Kind != work.ItemKindCoopReview {
		t.Fatalf("after a restart: progress %+v, snapshot %+v, item kind %q (%v)", got.Progress, got.Attempts[1].Snapshot, got.Items[1].Kind, err)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM work_progress WHERE escalated = 1 AND review_item = 'review:9'"); n != 1 {
		t.Fatalf("%d progress rows with the review, want 1", n)
	}
}
