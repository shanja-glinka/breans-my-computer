package worksqlite_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// bridgeGrant is the Bridge grant of the fixture scope with counters first..last (IMPL-083 phase 4 L1).
func bridgeGrant(first, last int64) workleasev1.RouteGrant {
	g := assistantGrant()
	g.Route, g.FirstCounter, g.LastCounter = workleasev1.RouteBridge, first, last
	return g
}

func TestBridgeKeysFollowGrantsAndSkipUsedCounters(t *testing.T) {
	f := openAssistantFixture(t)
	ctx := t.Context()
	epoch, routed, err := f.store.WorkRouteEpoch(ctx, workID)
	if err != nil || !routed || epoch != 1 {
		t.Fatalf("route epoch = %d %v %v, want 1 routed", epoch, routed, err)
	}
	if _, routed, err := f.store.WorkRouteEpoch(ctx, "other-work"); err != nil || routed {
		t.Fatalf("unrouted work reads as routed: %v %v", routed, err)
	}
	if keys, err := f.store.BridgeKeys(ctx, workID, 1, 4); err != nil || len(keys) != 0 {
		t.Fatalf("keys before a Bridge grant = %v %v", keys, err)
	}
	if err := f.store.SaveBridgeGrant(ctx, assistantGrant()); !errors.Is(err, workleasev1.ErrInvalid) {
		t.Fatalf("a local grant saved as Bridge: %v", err)
	}
	if err := f.store.SaveBridgeGrant(ctx, bridgeGrant(1, 3)); err != nil {
		t.Fatal(err)
	}
	keys, err := f.store.BridgeKeys(ctx, workID, 1, 5)
	if err != nil || len(keys) != 3 {
		t.Fatalf("keys = %v %v, want three", keys, err)
	}
	for i, key := range keys {
		want, _ := workleasev1.ExecutionID(workID, 1, workleasev1.RouteBridge, int64(i+1))
		if key != want {
			t.Fatalf("key %d = %q, want %q", i, key, want)
		}
		if g, ok, err := f.store.BridgeGrantOf(ctx, workID, key); err != nil || !ok || g.FirstCounter != 1 || g.LastCounter != 3 {
			t.Fatalf("grant of %q = %+v %v %v", key, g, ok, err)
		}
	}
	local, _ := workleasev1.ExecutionID(workID, 1, workleasev1.RouteLocal, 1)
	if _, ok, err := f.store.BridgeGrantOf(ctx, workID, local); err != nil || ok {
		t.Fatalf("a local key has a Bridge grant: %v %v", ok, err)
	}
	// An attempt carrying the second key uses it and the one before it; only the third stays free.
	if _, _, err := f.store.Apply(ctx, workID, "attempt", "attempt", func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		st.Items = append(st.Items, work.Item{
			ID: "i1", WorkID: workID, AuthorID: "owner", LeadID: "p1", AssigneeID: "p1",
			AddressedTo: "p1", Goal: "goal", State: work.ItemRunning, Revision: 1, AcceptedSeq: 1, Generation: 1, Attempts: 1,
		})
		st.Attempts = append(st.Attempts, work.Attempt{
			ID: "a1", ItemID: "i1", Generation: 1, ExecutionRequestID: keys[1],
			ParticipantID: "p1", Outcome: work.OutcomeOpen,
		})
		return st, nil, nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	rest, err := f.store.BridgeKeys(ctx, workID, 1, 5)
	if err != nil || len(rest) != 1 || rest[0] != keys[2] {
		t.Fatalf("keys after use = %v %v, want [%s]", rest, err, keys[2])
	}
	if err := f.store.SaveBridgeGrant(ctx, bridgeGrant(4, 5)); err != nil {
		t.Fatal(err)
	}
	if more, err := f.store.BridgeKeys(ctx, workID, 1, 2); err != nil || len(more) != 2 || more[0] != keys[2] {
		t.Fatalf("keys over two grants = %v %v", more, err)
	}
	if more, err := f.store.BridgeKeys(ctx, workID, 2, 2); err != nil || len(more) != 0 {
		t.Fatalf("keys of another epoch = %v %v", more, err)
	}
}

// coreGrants is Core's answer to a registration that asks for the next Bridge grant.
type coreGrants struct {
	grant workleasev1.RouteGrant
	found bool
	asked int
}

func (c *coreGrants) BridgeGrant(context.Context, work.Work) (workleasev1.RouteGrant, bool, error) {
	c.asked++
	return c.grant, c.found, nil
}

// readyItem makes one item of the fixture ready for p1.
func readyItem(t *testing.T, f *assistantFixture, id string) {
	t.Helper()
	if _, _, err := f.store.Apply(t.Context(), workID, "ready-"+id, "ready-"+id, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		st.Items = append(st.Items, work.Item{
			ID: id, WorkID: workID, AuthorID: "owner", LeadID: "p1", AssigneeID: "p1",
			AddressedTo: "p1", Goal: "goal " + id, State: work.ItemReady, Revision: 1, AcceptedSeq: 1,
		})
		return st, nil, nil, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func scheduleOnce(t *testing.T, f *assistantFixture, grants workruntime.BridgeGrants) work.State {
	t.Helper()
	uc := workruntime.NewSchedule(f.store, idgen.NewRandom())
	if grants != nil {
		uc.WithBridgeGrants(grants)
	}
	if _, err := uc.Execute(t.Context(), workruntime.ScheduleRequest{WorkID: workID, Origin: threadcore.OriginSystem}); err != nil {
		t.Fatal(err)
	}
	st, err := f.store.Load(t.Context(), workID)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// A routed Work starts no attempt on a random id: with no Bridge grant and none from Core it waits; with a grant from Core it
// starts on the first key of that grant.
func TestScheduleOfRoutedWorkUsesBridgeKeysOnly(t *testing.T) {
	f := openAssistantFixture(t)
	readyItem(t, f, "i1")
	core := &coreGrants{}
	if st := scheduleOnce(t, f, core); len(st.Attempts) != 0 || core.asked != 1 {
		t.Fatalf("attempts without a grant = %+v, asked %d", st.Attempts, core.asked)
	}
	core.grant, core.found = bridgeGrant(1, 8), true
	st := scheduleOnce(t, f, core)
	first, _ := workleasev1.ExecutionID(workID, 1, workleasev1.RouteBridge, 1)
	if len(st.Attempts) != 1 || st.Attempts[0].ExecutionRequestID != first || core.asked != 2 {
		t.Fatalf("attempts with a grant = %+v, asked %d", st.Attempts, core.asked)
	}
	// The stored grant still holds enough keys: Core is not asked again, and the next attempt takes the next key.
	readyItem(t, f, "i2")
	st = scheduleOnce(t, f, core)
	second, _ := workleasev1.ExecutionID(workID, 1, workleasev1.RouteBridge, 2)
	if len(st.Attempts) != 2 || st.Attempts[1].ExecutionRequestID != second || core.asked != 2 {
		t.Fatalf("second attempt = %+v, asked %d", st.Attempts, core.asked)
	}
}

// A grant of another Work or route is refused, and nothing is started on it.
func TestScheduleRefusesForeignBridgeGrant(t *testing.T) {
	f := openAssistantFixture(t)
	readyItem(t, f, "i1")
	foreign := bridgeGrant(1, 8)
	foreign.Scope.WorkID = "other-work"
	uc := workruntime.NewSchedule(f.store, idgen.NewRandom()).WithBridgeGrants(&coreGrants{grant: foreign, found: true})
	_, err := uc.Execute(t.Context(), workruntime.ScheduleRequest{WorkID: workID, Origin: threadcore.OriginSystem})
	if !errors.Is(err, workleasev1.ErrInvalid) || !strings.Contains(err.Error(), "bridge grant") {
		t.Fatalf("foreign grant = %v", err)
	}
}
