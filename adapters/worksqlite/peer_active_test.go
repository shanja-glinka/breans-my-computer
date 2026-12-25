package worksqlite_test

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestAPeerWithOnlyServiceItemsIsNotActive checks that PeerFolders agrees with State.HasOpenTasks: the items the platform opens for its own
// service (inbox, coordination, observation, review of the cooperator) do not make a neighbour work active, and a task does.
func TestAPeerWithOnlyServiceItemsIsNotActive(t *testing.T) {
	ctx := t.Context()
	store := openStore(t, dataDir(t))
	w := sampleWork()
	w.ID = "peer"
	service := []work.Item{
		{ID: "s1", WorkID: "peer", AssigneeID: "p1", Kind: work.ItemKindInbox, State: work.ItemRunning},
		{ID: "s2", WorkID: "peer", AssigneeID: "p1", Kind: work.ItemKindCoordination, State: work.ItemReady},
		{ID: "s3", WorkID: "peer", AssigneeID: "p1", Kind: work.ItemKindObservation, State: work.ItemRunning},
		{ID: "s4", WorkID: "peer", AssigneeID: "p1", Kind: work.ItemKindCoopReview, State: work.ItemReady},
	}
	put := func(items []work.Item, seq int64) {
		t.Helper()
		st := work.State{Work: w, Items: items, NextSeq: seq + 1}
		if _, _, err := store.Apply(ctx, "peer", "reg-"+items[len(items)-1].ID, "fp", fixedTransition(st, []work.Event{{Seq: seq, Kind: work.EventWorkRegistered, CommandRef: "r", Origin: threadcore.OriginSystem}}, nil)); err != nil {
			t.Fatal(err)
		}
	}
	put(service, 1)
	if err := store.SetFolder(ctx, "peer", "/p", "write"); err != nil {
		t.Fatal(err)
	}
	active := func() bool {
		t.Helper()
		peers, err := store.PeerFolders(ctx, workID)
		if err != nil || len(peers) != 1 {
			t.Fatalf("peers: %+v %v", peers, err)
		}
		return peers[0].Active
	}
	if active() {
		t.Fatal("a neighbour with service items only has no open task")
	}
	put(append(service, work.Item{ID: "t1", WorkID: "peer", AssigneeID: "p1", State: work.ItemReady}), 2)
	if !active() {
		t.Fatal("a neighbour with an open task is active")
	}
}
