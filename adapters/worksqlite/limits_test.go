package worksqlite_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// serviceLimitsOf are limits that differ from the defaults of the domain in every field, the four of step 6 and the five of
// step 8.
func serviceLimitsOf() work.Limits {
	return work.Limits{
		MaxParallelPerParticipant: 2, MaxAttempts: 3, MaxReviewRounds: 1,
		InboxTurnsPerHour: 5, ReconsiderMinMs: 30_000, ReconsiderMaxMs: 7_200_000, ContinuesPerItem: 11,
		ProviderDeferralMs: 600_000, CooperatorTurnsPerHour: 7, NoProgressTurns: 2, AmbientTurnsPerHour: 3, AnswerWindowMs: 900_000,
	}
}

// TestServiceLimitsRoundTrip (10E-0): every limit survives a write, a load, a reopen and a later update of the work row.
func TestServiceLimitsRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := sampleState()
	want.Work.Limits = serviceLimitsOf()
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, sampleEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil || !reflect.DeepEqual(loaded.Work.Limits, want.Work.Limits) {
		t.Fatalf("limits = %+v (%v), want %+v", loaded.Work.Limits, err, want.Work.Limits)
	}

	// A new revision rewrites the row with other limits.
	changed := loaded
	changed.Work.ConfigRevision = "rev-next"
	changed.Work.Limits.CooperatorTurnsPerHour, changed.Work.Limits.AnswerWindowMs = 9, 123
	changed.NextSeq++
	ev := []work.Event{{Seq: changed.NextSeq - 1, Kind: work.EventWorkReconfigured, CommandRef: "c", Origin: threadcore.OriginHuman}}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(changed, ev, nil)); err != nil {
		t.Fatalf("update: %v", err)
	}
	closeStore(t, store)
	reopened := openStore(t, dir)
	defer closeStore(t, reopened)
	again, err := reopened.Load(ctx, workID)
	if err != nil || !reflect.DeepEqual(again.Work.Limits, changed.Work.Limits) {
		t.Fatalf("limits after reopen = %+v (%v), want %+v", again.Work.Limits, err, changed.Work.Limits)
	}
}

// versionSevenDatabase builds the database file of the build before this step in dir: the first seven migrations applied
// and one cooperating work written with the columns of that time.
func versionSevenDatabase(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "work.db")
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Ping(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 0"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"0001_init", "0002_projection", "0003_roles", "0004_folder_salt", "0005_creations", "0006_cooperation", "0007_conditions"} {
		body, err := os.ReadFile(filepath.Join("migrations", name+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	for _, stmt := range []string{
		`INSERT INTO works (id, owner_id, representative_id, config_revision, max_parallel_per_participant, max_attempts, next_seq, coop,
inbox_turns_per_hour, reconsider_min_ms, reconsider_max_ms, continues_per_item) VALUES ('w7', 'owner', 'p1', 'rev', 1, 3, 5, 1, 4, 30000, 7200000, 9)`,
		`INSERT INTO participants (work_id, position, id, agent_id, kind, inbox_cursor) VALUES ('w7', 0, 'p1', 'agent-1', '', 3)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	return path
}

// TestMigrationEightOpensADatabaseOfVersionSeven: the database is copied before the step, the step only adds, the work of
// version 7 loads with the limits of step 6 as they were and the new ones at zero (the defaults of the domain), and the
// work then takes the new limits.
func TestMigrationEightOpensADatabaseOfVersionSeven(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	path := versionSevenDatabase(t, dir)
	store := openStore(t, dir)
	defer closeStore(t, store)

	st, err := store.Load(ctx, "w7")
	if err != nil {
		t.Fatal(err)
	}
	want := work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 3, InboxTurnsPerHour: 4, ReconsiderMinMs: 30_000, ReconsiderMaxMs: 7_200_000, ContinuesPerItem: 9}
	if !reflect.DeepEqual(st.Work.Limits, want) || !st.Work.Coop || st.NextSeq != 5 {
		t.Fatalf("a work of version 7 loaded as %+v, want limits %+v", st.Work, want)
	}
	if schemaVersionOf(t, path) != newestVersion { // 0009 and every later step follow 0008 directly
		t.Fatalf("schema version = %d, want %d", schemaVersionOf(t, path), newestVersion)
	}
	bak := path + ".v7.bak"
	if schemaVersionOf(t, bak) != 7 {
		t.Fatalf("the copy is at version %d, want 7", schemaVersionOf(t, bak))
	}
	copyDB, err := sql.Open("sqlite3", "file:"+bak+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = copyDB.Close() }()
	var columns int
	if err := copyDB.QueryRow("SELECT COUNT(*) FROM pragma_table_info('works') WHERE name IN ('provider_deferral_ms', 'answer_window_ms')").Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("the copy already has the new columns (%d, %v)", columns, err)
	}

	// The work then takes the new limits.
	st.Work.Limits = serviceLimitsOf()
	st.Work.ConfigRevision = "rev-2"
	st.NextSeq++
	ev := []work.Event{{Seq: st.NextSeq - 1, Kind: work.EventWorkReconfigured, CommandRef: "c", Origin: threadcore.OriginHuman}}
	if _, _, err := store.Apply(ctx, "w7", "cmd-new", "fp", fixedTransition(st, ev, nil)); err != nil {
		t.Fatalf("write with the new limits: %v", err)
	}
	if again, _ := store.Load(ctx, "w7"); !reflect.DeepEqual(again.Work.Limits, serviceLimitsOf()) {
		t.Fatalf("the new limits were not stored: %+v", again.Work.Limits)
	}
}

// TestSetServiceLimitsRecordsTheFrozenLimitsOnce (K120, Assignment): the limits Core froze come from the answer to the first
// registration and are written by their own statement; once the cooperation is recorded a later call changes nothing, an
// invalid set is refused, and a work that is not registered is left alone.
func TestSetServiceLimitsRecordsTheFrozenLimitsOnce(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	defer closeStore(t, store)
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(sampleState(), sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	frozen := serviceLimitsOf()
	if err := store.SetServiceLimits(ctx, workID, frozen); err != nil {
		t.Fatalf("set limits: %v", err)
	}
	st, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	want := sampleState().Work.Limits
	want.InboxTurnsPerHour, want.ReconsiderMinMs, want.ReconsiderMaxMs, want.ContinuesPerItem = frozen.InboxTurnsPerHour, frozen.ReconsiderMinMs, frozen.ReconsiderMaxMs, frozen.ContinuesPerItem
	want.ProviderDeferralMs, want.CooperatorTurnsPerHour, want.NoProgressTurns = frozen.ProviderDeferralMs, frozen.CooperatorTurnsPerHour, frozen.NoProgressTurns
	want.AmbientTurnsPerHour, want.AnswerWindowMs = frozen.AmbientTurnsPerHour, frozen.AnswerWindowMs
	if !reflect.DeepEqual(st.Work.Limits, want) {
		t.Fatalf("limits = %+v, want %+v (the basic limits stay)", st.Work.Limits, want)
	}
	// Until the cooperation is recorded, a repeated confirmation writes the same values again; after it nothing changes.
	if err := store.SetCoop(ctx, workID); err != nil {
		t.Fatal(err)
	}
	other := frozen
	other.CooperatorTurnsPerHour, other.AnswerWindowMs = 99, 1
	if err := store.SetServiceLimits(ctx, workID, other); err != nil {
		t.Fatalf("set limits after the cooperation: %v", err)
	}
	if again, _ := store.Load(ctx, workID); !reflect.DeepEqual(again.Work.Limits, want) || !again.Work.Coop {
		t.Fatalf("limits after the cooperation = %+v, want the first ones %+v", again.Work.Limits, want)
	}
	for name, bad := range map[string]work.Limits{
		"negative":       {CooperatorTurnsPerHour: -1},
		"bounds":         {ReconsiderMinMs: 9_000, ReconsiderMaxMs: 1_000},
		"default bounds": {ReconsiderMaxMs: 1_000}, // the default nearest, 60 s, is after the furthest (M1)
		"negative field": {AnswerWindowMs: -5},
	} {
		if err := store.SetServiceLimits(ctx, workID, bad); err == nil {
			t.Errorf("%s limits were accepted", name)
		}
	}
	if err := store.SetServiceLimits(ctx, "unregistered", frozen); err != nil {
		t.Errorf("a work that is not registered: %v", err)
	}
	if err := store.SetServiceLimits(ctx, "", frozen); err == nil {
		t.Error("an empty work id was accepted")
	}
}
