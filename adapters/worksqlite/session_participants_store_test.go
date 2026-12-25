package worksqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheSessionSettingsOfParticipantsAreStored (IMPL-072, D-148, migration 0042): the settings of single participants Core froze are written
// with the other limits and read back after the store is opened again; a list out of bounds or order is refused and leaves the row as it was;
// a column damaged outside the store (not JSON, or out of bounds) is refused on read rather than trusted, and the CHECK of the column refuses
// a value that is not a JSON list.
func TestTheSessionSettingsOfParticipantsAreStored(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	if _, _, err := store.Apply(ctx, workID, "seed", "seed", fixedTransition(sampleState(), sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	if seeded, err := store.Load(ctx, workID); err != nil || seeded.Work.Limits.SessionParticipants != nil {
		t.Fatalf("a work without settings of participants: %+v, %v", seeded.Work.Limits, err)
	}
	for _, bad := range [][]work.SessionSetting{
		{{ParticipantID: "p-b", BudgetTokens: 20_000}, {ParticipantID: "p-a", BudgetTokens: 20_000}},
		{{ParticipantID: "p-a", BudgetTokens: 2_000_000}},
		{{ParticipantID: "p-a"}},
	} {
		if err := store.SetServiceLimits(ctx, workID, work.Limits{SessionParticipants: bad}); err == nil {
			t.Fatalf("invalid settings accepted: %+v", bad)
		}
	}
	want := []work.SessionSetting{{ParticipantID: "p-a", BudgetTokens: 64_000}, {ParticipantID: work.CooperatorID, PressurePercent: 60}}
	if err := store.SetServiceLimits(ctx, workID, work.Limits{SessionBudgetTokens: 200_000, SessionParticipants: want}); err != nil {
		t.Fatal(err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	got, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if l := got.Work.Limits; l.SessionBudgetTokens != 200_000 || !slices.Equal(l.SessionParticipants, want) {
		t.Fatalf("after reopening: %+v", l)
	}
	if s := got.Work.Limits.SessionFor("p-a"); s.Budget != 64_000 || s.BudgetFrom != work.SessionFromParticipant {
		t.Fatalf("the participant's budget: %+v", s)
	}
	closeStore(t, store)

	db, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, "work.db")+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("UPDATE works SET session_participants = 'not json' WHERE id = ?", workID); err == nil {
		t.Fatal("the CHECK of the column took a value that is not a JSON list")
	}
	if _, err := db.Exec(`UPDATE works SET session_participants = '[{"participantId":"p-a","budgetTokens":5}]' WHERE id = ?`, workID); err != nil {
		t.Fatal(err)
	}
	store = openStore(t, dir)
	defer func() { closeStore(t, store) }()
	if _, err := store.Load(ctx, workID); err == nil {
		t.Fatal("a damaged column was trusted")
	}
}
