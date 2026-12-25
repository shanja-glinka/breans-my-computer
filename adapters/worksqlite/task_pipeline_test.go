package worksqlite_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The pipeline of a task posted to a role (work.Item.After, IMPL-070, D-126) survives in the local store: a reload that lost it
// would hand the task out at once, before the stages it follows have passed.

// pipelineState returns the queued sample state with a second queued task that follows the first one and a ready sibling.
func pipelineState() work.State {
	st := queuedState()
	st.Items = append(st.Items, work.Item{
		ID: "q2", WorkID: workID, AuthorID: "owner", LeadID: "p1", Goal: "second stage", Role: "builder",
		State: work.ItemAccepted, Revision: 1, AcceptedSeq: 12, QueueRole: "builder", QueuedAtMs: 5_000,
		After: []string{queuedItemID, "q0"},
	})
	return st
}

// TestPipelineSurvivesAReopen: the ids come back in the order they were listed, an item without a pipeline loads with nil, and
// the whole state is equal to what was written.
func TestPipelineSurvivesAReopen(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := pipelineState()
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, queuedEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if n := countRows(t, dir, `SELECT COUNT(*) FROM items WHERE id = 'q2' AND after_items = '["q1","q0"]'`); n != 1 {
		t.Fatalf("the pipeline is not in the column (%d rows)", n)
	}
	if n := countRows(t, dir, `SELECT COUNT(*) FROM items WHERE after_items <> ''`); n != 1 {
		t.Fatalf("%d rows hold a pipeline, want 1: an item without one must store the empty text", n)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	second, ok := loaded.Item("q2")
	if !ok || !reflect.DeepEqual(second.After, []string{queuedItemID, "q0"}) {
		t.Fatalf("pipeline after a reopen = %+v", second.After)
	}
	if first := queuedItem(t, loaded); first.After != nil {
		t.Fatalf("an item without a pipeline loaded with %#v, want nil", first.After)
	}
	if !reflect.DeepEqual(loaded, want) {
		t.Fatalf("state after a reopen differs:\n got %+v\nwant %+v", loaded, want)
	}
}

// TestPipelineIsRewrittenWhenItChanges: a changed pipeline is an item change that is written, and one cleared to none goes back
// to the empty text.
func TestPipelineIsRewrittenWhenItChanges(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	defer closeStore(t, store)
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(pipelineState(), queuedEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range loaded.Items {
		if loaded.Items[i].ID == "q2" {
			loaded.Items[i].After = nil
		}
	}
	loaded.NextSeq++
	events := []work.Event{{Seq: 13, Kind: work.EventItemQueued, ItemID: "q2", CommandRef: "cmd-2"}}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(loaded, events, nil)); err != nil {
		t.Fatalf("apply the cleared pipeline: %v", err)
	}
	if n := countRows(t, dir, `SELECT COUNT(*) FROM items WHERE after_items <> ''`); n != 0 {
		t.Fatalf("%d rows still hold a pipeline after it was cleared", n)
	}
}

// TestMigrationEighteenOpensADatabaseOfVersionSeventeen: the work of version 17 loads with no pipeline, the database is copied
// at its old version, and the item behaves as before.
func TestMigrationEighteenOpensADatabaseOfVersionSeventeen(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	path := versionSixteenDatabase(t, dir)
	// Rewind to what version 17 was: the database of version 16 plus the step of 17, then the pipeline column dropped by
	// never applying 0018 (the helper stops at sixteen, so apply 0017 by hand).
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join("migrations", "0017_task_queue.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(body)); err != nil {
		t.Fatalf("apply 0017: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store := openStore(t, dir)
	defer closeStore(t, store)
	st, err := store.Load(ctx, "w16")
	if err != nil {
		t.Fatal(err)
	}
	if it := st.Items[0]; it.After != nil || it.State != work.ItemReady || it.AssigneeID != "p1" {
		t.Fatalf("an item of version 17 loaded as %+v", it)
	}
	if schemaVersionOf(t, path) != newestVersion {
		t.Fatalf("schema version = %d, want %d", schemaVersionOf(t, path), newestVersion)
	}
	if schemaVersionOf(t, path+".v17.bak") != 17 {
		t.Fatalf("the copy is at version %d, want 17", schemaVersionOf(t, path+".v17.bak"))
	}
}

// TestCorruptPipelineColumnIsRefused: a column that is not a list of ids is a corrupt row; the load fails and names the item.
func TestCorruptPipelineColumnIsRefused(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(pipelineState(), queuedEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	closeStore(t, store)
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, "work.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE items SET after_items = '{not a list' WHERE id = 'q2'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store = openStore(t, dir)
	defer closeStore(t, store)
	if _, err := store.Load(ctx, workID); err == nil || !strings.Contains(err.Error(), "q2") {
		t.Fatalf("load of a corrupt pipeline column: err = %v", err)
	}
}
