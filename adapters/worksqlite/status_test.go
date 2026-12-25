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

// versionEightDatabase builds the database file of the build before this step in dir: the first eight migrations applied and
// one cooperating work written with the columns of that time, with one item.
func versionEightDatabase(t *testing.T, dir string) string {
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
	for _, name := range []string{"0001_init", "0002_projection", "0003_roles", "0004_folder_salt", "0005_creations", "0006_cooperation", "0007_conditions", "0008_limits"} {
		body, err := os.ReadFile(filepath.Join("migrations", name+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	for _, stmt := range []string{
		`INSERT INTO works (id, owner_id, representative_id, config_revision, max_parallel_per_participant, max_attempts, next_seq, coop)
VALUES ('w8', 'owner', 'p1', 'rev', 1, 3, 5, 1)`,
		`INSERT INTO participants (work_id, position, id, agent_id, kind, inbox_cursor) VALUES ('w8', 0, 'p1', 'agent-1', '', 3)`,
		`INSERT INTO items (work_id, id, position, author_id, lead_id, assignee_id, addressed_to, parent_id, source_message_id, handover_to, state, wait_reason,
failure_reason, revision, accepted_seq, generation, attempts_used, role, review_of, fix_of, wait_detail, kind, request_message_id, continues, condition, reconsider_at_ms)
VALUES ('w8', 'i1', 0, 'owner', 'p1', 'p1', 'p1', '', '', '', 'ready', '', '', 2, 1, 0, 0, '', '', '', '', '', '', 0, '', 0)`,
		`INSERT INTO item_goals (work_id, item_id, goal) VALUES ('w8', 'i1', 'do it')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	return path
}

// TestMigrationNineOpensADatabaseOfVersionEight (10F-A): the database is copied before the step, the step only adds, the work
// of version 8 loads as it was with no status and an item that observes nothing, and the work then takes a status and an
// observation item with the range of its events.
func TestMigrationNineOpensADatabaseOfVersionEight(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	path := versionEightDatabase(t, dir)
	store := openStore(t, dir)
	defer closeStore(t, store)

	st, err := store.Load(ctx, "w8")
	if err != nil {
		t.Fatal(err)
	}
	if st.Status != nil || !st.Work.Coop || st.NextSeq != 5 || len(st.Items) != 1 {
		t.Fatalf("a work of version 8 loaded as %+v", st)
	}
	if it := st.Items[0]; it.ObservesItemID != "" || it.ObserveSinceSeq != 0 || it.ObserveUpToSeq != 0 || it.Goal != "do it" || it.State != work.ItemReady {
		t.Fatalf("item of version 8 = %+v", it)
	}
	if schemaVersionOf(t, path) != newestVersion {
		t.Fatalf("schema version = %d, want %d", schemaVersionOf(t, path), newestVersion)
	}
	bak := path + ".v8.bak"
	if schemaVersionOf(t, bak) != 8 {
		t.Fatalf("the copy is at version %d, want 8", schemaVersionOf(t, bak))
	}
	copyDB, err := sql.Open("sqlite3", "file:"+bak+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = copyDB.Close() }()
	var found int
	if err := copyDB.QueryRow("SELECT (SELECT COUNT(*) FROM sqlite_master WHERE name = 'work_status') + (SELECT COUNT(*) FROM pragma_table_info('items') WHERE name = 'observes_item')").Scan(&found); err != nil || found != 0 {
		t.Fatalf("the copy already has the objects of the step (%d, %v)", found, err)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM work_status"); n != 0 {
		t.Fatalf("%d status rows after the migration", n)
	}

	next := st
	next.Items = append(append([]work.Item(nil), st.Items...), work.Item{
		ID: "obs1", WorkID: "w8", AuthorID: work.CooperatorID, LeadID: work.AmbientID, AssigneeID: work.AmbientID, AddressedTo: work.AmbientID, Goal: "look",
		Kind: work.ItemKindObservation, State: work.ItemReady, Revision: 2, AcceptedSeq: 5, ObservesItemID: "i1", ObserveSinceSeq: 2, ObserveUpToSeq: 4,
	})
	next.Work.Participants = append(append([]work.Participant(nil), st.Work.Participants...), work.Participant{ID: work.AmbientID, AgentID: "system:ambient-work", Kind: work.ParticipantAmbient})
	next.Status = &work.WorkStatus{Text: "started", BasisSeq: 4, AuthorID: work.CooperatorID, AtMs: 1_700_000, Version: 1}
	next.NextSeq = 7
	ev := []work.Event{
		{Seq: 5, Kind: work.EventObservationRequested, ItemID: "obs1", CommandRef: "c", Origin: threadcore.OriginAgent},
		{Seq: 6, Kind: work.EventStatusPublished, CommandRef: "c", Origin: threadcore.OriginAgent},
	}
	if _, _, err := store.Apply(ctx, "w8", "cmd-8", "fp", fixedTransition(next, ev, nil)); err != nil {
		t.Fatalf("first command after the migration: %v", err)
	}
	again, err := store.Load(ctx, "w8")
	if err != nil || !reflect.DeepEqual(again.Status, next.Status) || !reflect.DeepEqual(again.Items[1], next.Items[1]) {
		t.Fatalf("status %+v, item %+v (%v)", again.Status, again.Items[1], err)
	}
}

// TestStatusAndObservationSurviveAReload (10F-A): the last status is one row that the next version replaces, the observation
// item keeps its range through every later command, a restart reads both back, and a state that drops a status is refused.
func TestStatusAndObservationSurviveAReload(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	st, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Status != nil {
		t.Fatalf("a sample with no status loaded %+v", st.Status)
	}

	first := st
	first.Items = append(append([]work.Item(nil), st.Items...), work.Item{
		ID: "obs1", WorkID: workID, AuthorID: "p1", LeadID: "p2", AssigneeID: "p2", AddressedTo: "p2", Goal: "look at i1",
		Kind: work.ItemKindObservation, State: work.ItemReady, Revision: 2, AcceptedSeq: 12, ObservesItemID: "i1", ObserveSinceSeq: 3, ObserveUpToSeq: 11,
	})
	first.Status = &work.WorkStatus{Text: "going well", BasisSeq: 11, AuthorID: "p1", AtMs: 1_000, Version: 1}
	first.NextSeq = 14
	evs := []work.Event{
		{Seq: 12, Kind: work.EventObservationRequested, ItemID: "obs1", CommandRef: "cmd-2", Origin: threadcore.OriginAgent},
		{Seq: 13, Kind: work.EventStatusPublished, CommandRef: "cmd-2", Origin: threadcore.OriginAgent},
	}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(first, evs, nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	// A later version replaces the row; the observation item changes state and keeps its range.
	second := first
	second.Items = append([]work.Item(nil), first.Items...)
	second.Items[3].State, second.Items[3].Revision = work.ItemDone, 3
	second.Status = &work.WorkStatus{Text: "done soon", BasisSeq: 13, AuthorID: "p1", AtMs: 2_000, Version: 2}
	second.NextSeq = 15
	if _, _, err := store.Apply(ctx, workID, "cmd-3", "fp-3", fixedTransition(second, []work.Event{{Seq: 14, Kind: work.EventStatusPublished, CommandRef: "cmd-3", Origin: threadcore.OriginAgent}}, nil)); err != nil {
		t.Fatalf("second status: %v", err)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM work_status"); n != 1 {
		t.Fatalf("%d status rows, want the one that the next version replaced", n)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	got, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Status, second.Status) || !reflect.DeepEqual(got.Items[3], second.Items[3]) {
		t.Fatalf("status %+v, item %+v; want %+v, %+v", got.Status, got.Items[3], second.Status, second.Items[3])
	}
	if got.Items[3].ObservesItemID != "i1" || got.Items[3].ObserveSinceSeq != 3 || got.Items[3].ObserveUpToSeq != 11 {
		t.Fatalf("the range of the observation = %+v", got.Items[3])
	}

	// A status is never taken back: a state without one after a state with one is refused, and nothing is written.
	broken := got
	broken.Status = nil
	broken.NextSeq = 16
	if _, _, err := store.Apply(ctx, workID, "cmd-4", "fp-4", fixedTransition(broken, []work.Event{{Seq: 15, Kind: work.EventStatusPublished, CommandRef: "cmd-4", Origin: threadcore.OriginAgent}}, nil)); err == nil {
		t.Fatal("a state that dropped the status was written")
	}
	if again, _ := store.Load(ctx, workID); !reflect.DeepEqual(again.Status, second.Status) {
		t.Fatalf("status after a refused command = %+v", again.Status)
	}
}
