package worksqlite_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// conditionState is sampleState with a standing condition of the root i1, the snapshot of an attempt that showed it, and
// an attempt whose result was marked stale.
func conditionState() work.State {
	st := sampleState()
	st.Conditions = []work.Condition{
		{ID: "c1", RootItemID: "i1", MessageID: "m1", Interpretation: "the owner means it", AuthorID: "owner", Seq: 10},
		{ID: "c2", RootItemID: "i1", MessageID: "m1", AuthorID: "p1", Seq: 11, ExecutionRequestID: "ex-2"},
	}
	st.Attempts[1].StaleConditions = true
	st.Attempts[1].Snapshot = work.Snapshot{ConfigRevision: "rev-7", Role: "dev", Schema: true, Context: "layer", ConditionsUpTo: 10, InboxUpTo: 5, SchemaKind: work.SchemaKindV2}
	return st
}

// TestConditionsStaleMarkAndSnapshotRoundTrip: the conditions, the stale mark of an attempt and the position of the
// conditions in a snapshot are stored and loaded as they were written, and a condition is written once.
func TestConditionsStaleMarkAndSnapshotRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := conditionState()
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, want) {
		t.Fatalf("load returned %+v, want %+v", loaded, want)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM conditions WHERE work_id = 'work-1'"); n != 2 {
		t.Fatalf("condition rows = %d, want 2", n)
	}

	// A stale mark that arrives later is an update of the attempt, and a condition that changes or leaves is refused.
	later := conditionState()
	later.Attempts[2].StaleConditions = true
	later.NextSeq = 13
	ev := []work.Event{{Seq: 12, Kind: work.EventResultStaleConditions, ItemID: "i2", CommandRef: "cmd-2", Origin: threadcore.OriginAgent}}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(later, ev, nil)); err != nil {
		t.Fatalf("a later stale mark: %v", err)
	}
	if again, _ := store.Load(ctx, workID); !again.Attempts[2].StaleConditions || !again.Attempts[1].StaleConditions || again.Attempts[0].StaleConditions {
		t.Fatalf("stale marks = %v %v %v", again.Attempts[0].StaleConditions, again.Attempts[1].StaleConditions, again.Attempts[2].StaleConditions)
	}
	changed := later
	changed.Conditions = append([]work.Condition(nil), later.Conditions...)
	changed.Conditions[0].Interpretation = "rewritten"
	changed.NextSeq = 14
	ev = []work.Event{{Seq: 13, Kind: work.EventConditionRecorded, ItemID: "i1", CommandRef: "cmd-3", Origin: threadcore.OriginHuman}}
	if _, _, err := store.Apply(ctx, workID, "cmd-3", "fp-3", fixedTransition(changed, ev, nil)); err == nil || !strings.Contains(err.Error(), "condition") {
		t.Fatalf("a rewritten condition: %v, want a refusal that names the condition", err)
	}
	removed := later
	removed.Conditions = later.Conditions[:1]
	removed.NextSeq = 14
	if _, _, err := store.Apply(ctx, workID, "cmd-4", "fp-4", fixedTransition(removed, ev, nil)); err == nil || !strings.Contains(err.Error(), "condition") {
		t.Fatalf("a removed condition: %v, want a refusal that names the condition", err)
	}
	closeStore(t, store)

	reopened := openStore(t, dir)
	defer closeStore(t, reopened)
	if st, err := reopened.Load(ctx, workID); err != nil || len(st.Conditions) != 2 || !st.Attempts[2].StaleConditions {
		t.Fatalf("reload after reopen: %v, %d conditions", err, len(st.Conditions))
	}
}

// versionSixDatabase builds the database file of the build before this step in dir: the first six migrations applied and
// one work written with the columns of that time, including an attempt with its snapshot and a message between participants.
func versionSixDatabase(t *testing.T, dir string) string {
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
	for _, name := range []string{"0001_init", "0002_projection", "0003_roles", "0004_folder_salt", "0005_creations", "0006_cooperation"} {
		body, err := os.ReadFile(filepath.Join("migrations", name+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	for _, stmt := range []string{
		`INSERT INTO works (id, owner_id, representative_id, config_revision, max_parallel_per_participant, max_attempts, next_seq, coop) VALUES ('w6', 'owner', 'p1', 'rev', 1, 3, 5, 1)`,
		`INSERT INTO participants (work_id, position, id, agent_id, kind, inbox_cursor) VALUES ('w6', 0, 'p1', 'agent-1', '', 3)`,
		`INSERT INTO items (work_id, id, position, author_id, lead_id, assignee_id, addressed_to, parent_id, source_message_id, handover_to, state, wait_reason, failure_reason, revision, accepted_seq, generation, attempts_used)
VALUES ('w6', 'i1', 0, 'owner', 'p1', 'p1', 'p1', '', 'm1', '', 'submitted', '', '', 3, 1, 1, 0)`,
		`INSERT INTO item_goals (work_id, item_id, goal) VALUES ('w6', 'i1', 'goal six')`,
		`INSERT INTO attempts (work_id, id, position, item_id, generation, execution_request_id, participant_id, outcome, started_at_ms) VALUES ('w6', 'a1', 0, 'i1', 1, 'ex-1', 'p1', 'submitted', 77)`,
		`INSERT INTO attempt_snapshots (work_id, attempt_id, config_revision, role, with_schema, context, schema_kind, inbox_up_to) VALUES ('w6', 'a1', 'rev', 'dev', 1, 'layer', 'v2', 3)`,
		`INSERT INTO messages (work_id, id, position, author_id, addressed_to, reply_to_question_id, text, item_id, seq, needs_clarification) VALUES ('w6', 'm1', 0, 'owner', 'p1', '', 'hello', 'i1', 2, 0)`,
		`INSERT INTO peer_messages (work_id, id, position, from_id, to_id, kind, text, item_id, reply_to, question_id, seq) VALUES ('w6', 'pm1', 0, 'p1', 'p1', 'note', 'fyi', 'i1', '', '', 4)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	return path
}

// TestMigrationSevenOpensADatabaseOfVersionSix: the database is copied before the step, the step only adds, the work of
// version 6 loads with no conditions, no stale mark and no position of conditions, and then takes the new fields.
func TestMigrationSevenOpensADatabaseOfVersionSix(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	path := versionSixDatabase(t, dir)
	store := openStore(t, dir)
	defer closeStore(t, store)

	st, err := store.Load(ctx, "w6")
	if err != nil {
		t.Fatal(err)
	}
	snap := st.Attempts[0].Snapshot
	if len(st.Conditions) != 0 || st.Attempts[0].StaleConditions || snap.ConditionsUpTo != 0 ||
		!st.Work.Coop || st.Work.Participants[0].InboxCursor != 3 || st.Attempts[0].StartedAtMs != 77 ||
		snap.SchemaKind != work.SchemaKindV2 || snap.InboxUpTo != 3 || len(st.PeerMessages) != 1 || st.Items[0].Goal != "goal six" {
		t.Fatalf("a work of version 6 loaded with other values: %+v", st)
	}
	if schemaVersionOf(t, path) != newestVersion { // the newest step: 0007 and every later step follow the copied version 6
		t.Fatalf("schema version = %d, want %d", schemaVersionOf(t, path), newestVersion)
	}
	bak := path + ".v6.bak"
	if schemaVersionOf(t, bak) != 6 {
		t.Fatalf("the copy is at version %d, want 6", schemaVersionOf(t, bak))
	}
	copyDB, err := sql.Open("sqlite3", "file:"+bak+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = copyDB.Close() }()
	var tables int
	if err := copyDB.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE name = 'conditions'").Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("the copy already has the conditions table (%d, %v)", tables, err)
	}

	// The work then takes the new fields.
	st.Conditions = []work.Condition{{ID: "c1", RootItemID: "i1", MessageID: "m1", Interpretation: "x", AuthorID: "owner", Seq: 5}}
	st.Attempts[0].StaleConditions = true
	st.NextSeq = 6
	ev := []work.Event{{Seq: 5, Kind: work.EventConditionRecorded, ItemID: "i1", CommandRef: "c", Origin: threadcore.OriginHuman}}
	if _, _, err := store.Apply(ctx, "w6", "cmd-new", "fp", fixedTransition(st, ev, nil)); err != nil {
		t.Fatalf("write with the new fields: %v", err)
	}
	if again, _ := store.Load(ctx, "w6"); len(again.Conditions) != 1 || !again.Attempts[0].StaleConditions {
		t.Fatalf("the new fields were not stored: %+v", again.Conditions)
	}
}
