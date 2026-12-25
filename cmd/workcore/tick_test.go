package main

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// tickClock is a clock fixed at one instant.
type tickClock struct{ at time.Time }

// Now returns the instant.
func (c tickClock) Now() time.Time { return c.at }

// TestPiledUpWaitsAreWokenInBoundsOfTheRealStore (F4): more waits than one event of the journal can hold are due at once, as
// after a long stop of the computer. On the real store every command is accepted, all the waits are woken in one pass, and
// no refusal is written.
func TestPiledUpWaitsAreWokenInBoundsOfTheRealStore(t *testing.T) {
	ctx := context.Background()
	store, err := worksqlite.Open(ctx, t.TempDir()+"/data", clock.NewSystem())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	const waiting = workbridgev1.MaxPayloadListEntries + 904
	w := work.Work{
		ID: "w-tick", OwnerID: "owner", RepresentativeID: "alice", ConfigRevision: "rev-1", Coop: true,
		Participants: []work.Participant{{ID: "alice", AgentID: "agent-a"}},
		Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 2},
	}
	items := make([]work.Item, 0, waiting)
	for i := range waiting {
		items = append(items, work.Item{
			ID: "w-" + strconv.Itoa(i), WorkID: w.ID, AuthorID: "owner", LeadID: "alice", AssigneeID: "alice", AddressedTo: "alice",
			Goal: "goal", State: work.ItemWaiting, WaitReason: work.WaitCondition, Condition: "c", ReconsiderAtMs: 1_000, Revision: 1, AcceptedSeq: int64(i + 1),
		})
	}
	// The state is seeded in commands of a thousand items: one payload is bounded in bytes as well as in entities.
	const chunk = 1000
	for n := 0; n*chunk < waiting; n++ {
		seq := int64(n + 1)
		seed := work.State{Work: w, Items: items[:min((n+1)*chunk, waiting)], NextSeq: seq + 1}
		ref := "seed-" + strconv.Itoa(n)
		kind := work.EventWorkRegistered
		if n > 0 {
			kind = work.EventItemAccepted
		}
		if _, _, err := store.Apply(ctx, w.ID, ref, "fp-"+ref, func(work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return seed, []work.Event{{Seq: seq, Kind: kind, CommandRef: ref, Origin: threadcore.OriginSystem}}, nil, nil
		}); err != nil {
			t.Fatalf("seed %d: %v", n, err)
		}
	}
	if err := store.SetCoop(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	tick := workruntime.NewTick(store, idgen.NewRandom(), tickClock{at: time.UnixMilli(5_000)})
	if _, err := tick.Execute(ctx, w.ID); err != nil {
		t.Fatalf("tick: %v", err)
	}
	st, err := store.Load(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range st.Items {
		if it.WaitReason == work.WaitCondition {
			t.Fatalf("item %q still waits after the pass", it.ID)
		}
	}
	if len(st.Items) != waiting {
		t.Fatalf("%d items", len(st.Items))
	}
}
