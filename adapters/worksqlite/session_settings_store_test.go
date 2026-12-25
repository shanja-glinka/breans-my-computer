package worksqlite_test

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheSessionSettingsOfAWorkAreStored (IMPL-072, D-148, migration 0042): the budget of the session of a task and the share of its warning that Core
// froze are written with the other limits of the policy and read back after the store is opened again; a work that sets none keeps zero, the
// defaults; a value outside its bounds is refused and leaves the row as it was.
func TestTheSessionSettingsOfAWorkAreStored(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	if _, _, err := store.Apply(ctx, workID, "seed", "seed", fixedTransition(sampleState(), sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	seeded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if l := seeded.Work.Limits; l.SessionBudgetTokens != 0 || l.SessionPressurePercent != 0 || l.SessionBudget() != work.DefaultSessionBudgetTokens {
		t.Fatalf("a work without settings: %+v", l)
	}
	for _, bad := range []work.Limits{{SessionBudgetTokens: 15_999}, {SessionBudgetTokens: 2_000_000}, {SessionPressurePercent: 20}, {SessionPressurePercent: 99}} {
		if err := store.SetServiceLimits(ctx, workID, bad); err == nil {
			t.Fatalf("out of bounds accepted: %+v", bad)
		}
	}
	if err := store.SetServiceLimits(ctx, workID, work.Limits{SessionBudgetTokens: 200_000, SessionPressurePercent: 80}); err != nil {
		t.Fatal(err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	defer func() { closeStore(t, store) }()
	got, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if l := got.Work.Limits; l.SessionBudgetTokens != 200_000 || l.SessionPressurePercent != 80 || l.SessionBudget() != 200_000 || l.SessionPressure() != 80 {
		t.Fatalf("after reopening: %+v", l)
	}
}
