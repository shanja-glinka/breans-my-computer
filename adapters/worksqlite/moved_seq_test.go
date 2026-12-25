package worksqlite_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// versionNineDatabase builds the database file of the build before F-010 in dir: the first nine migrations applied and one
// cooperating work with a progress row written with the columns of that time.
func versionNineDatabase(t *testing.T, dir string) string {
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
	for _, name := range []string{"0001_init", "0002_projection", "0003_roles", "0004_folder_salt", "0005_creations", "0006_cooperation", "0007_conditions", "0008_limits", "0009_status_observation"} {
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
VALUES ('w9', 'owner', 'p1', 'rev', 1, 3, 5, 1)`,
		`INSERT INTO participants (work_id, position, id, agent_id, kind, inbox_cursor) VALUES ('w9', 0, 'p1', 'agent-1', '', 3)`,
		`INSERT INTO work_progress (work_id, idle, paused, kinds, last_attempt) VALUES ('w9', 2, 1, 'no_progress,overdue', 'a3')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	return path
}

// TestMigrationTenOpensADatabaseOfVersionNine (F-010): the database is copied before the step, the step only adds, the
// progress of version 9 loads as it was with MovedSeq zero, and the work then keeps a MovedSeq across a restart.
func TestMigrationTenOpensADatabaseOfVersionNine(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	path := versionNineDatabase(t, dir)
	store := openStore(t, dir)

	st, err := store.Load(ctx, "w9")
	if err != nil {
		t.Fatal(err)
	}
	want := work.CoopProgress{Idle: 2, Paused: true, Kinds: []work.SignalKind{work.SignalNoProgress, work.SignalOverdue}, LastAttempt: "a3"}
	if st.Progress == nil || !reflect.DeepEqual(*st.Progress, want) {
		t.Fatalf("the progress of version 9 loaded as %+v, want %+v", st.Progress, want)
	}
	if schemaVersionOf(t, path) != newestVersion {
		t.Fatalf("schema version = %d, want %d", schemaVersionOf(t, path), newestVersion)
	}
	bak := path + ".v9.bak"
	if schemaVersionOf(t, bak) != 9 {
		t.Fatalf("the copy is at version %d, want 9", schemaVersionOf(t, bak))
	}
	copyDB, err := sql.Open("sqlite3", "file:"+bak+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = copyDB.Close() }()
	var found int
	if err := copyDB.QueryRow("SELECT COUNT(*) FROM pragma_table_info('work_progress') WHERE name = 'moved_seq'").Scan(&found); err != nil || found != 0 {
		t.Fatalf("the copy already has the column of the step (%d, %v)", found, err)
	}

	next := st
	moved := want
	moved.MovedSeq = 7
	next.Progress = &moved
	if _, _, err := store.Apply(ctx, "w9", "cmd-moved", "fp-moved", fixedTransition(next, nil, nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	got, err := store.Load(ctx, "w9")
	if err != nil || got.Progress == nil || !reflect.DeepEqual(*got.Progress, moved) {
		t.Fatalf("progress after the restart = %+v (%v), want %+v", got.Progress, err, moved)
	}
}

// TestMovedSeqSurvivesAReload (F-010): a change of only MovedSeq is a change of the progress and is stored, a later change
// replaces it, and the empty progress reads back as zero.
func TestMovedSeqSurvivesAReload(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	st, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	first := st
	first.Progress = &work.CoopProgress{Idle: 1, LastAttempt: "a3", MovedSeq: 9}
	if _, _, err := store.Apply(ctx, workID, "cmd-m1", "fp-m1", fixedTransition(first, nil, nil)); err != nil {
		t.Fatalf("first: %v", err)
	}
	second := first
	second.Progress = &work.CoopProgress{Idle: 1, LastAttempt: "a3", MovedSeq: 12}
	rec, _, err := store.Apply(ctx, workID, "cmd-m2", "fp-m2", fixedTransition(second, nil, nil))
	if err != nil || !rec.Applied {
		t.Fatalf("second: %+v, %v", rec, err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	got, err := store.Load(ctx, workID)
	if err != nil || !reflect.DeepEqual(got.Progress, second.Progress) {
		t.Fatalf("progress after reload = %+v (%v), want %+v", got.Progress, err, second.Progress)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM work_progress WHERE moved_seq = 12"); n != 1 {
		t.Fatalf("%d progress rows with moved_seq 12, want 1", n)
	}
}
