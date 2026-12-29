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

// newestVersion is the schema version of the newest step of this build, the version every migration test expects after
// opening an older database.
const newestVersion = 86

const dropFileTranscriptsSQL = `DROP TABLE file_transcripts; ALTER TABLE message_files DROP COLUMN voice_own; ALTER TABLE message_files DROP COLUMN voice_duration_ms; `

// TestRefusalCodeSurvivesARestart: the code of the refusal of an invalid action is a field of the attempt that the store
// writes, reads back after a restart and rewrites when it changes.
func TestRefusalCodeSurvivesARestart(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	want := sampleState()
	want.Attempts[0].Outcome = work.OutcomeFailed
	want.Attempts[0].FailureReason = work.ReasonInvalidActionOutput
	want.Attempts[0].RefusalCode = work.CodeResultNotShown
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(want, nil, nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	got, err := store.Load(ctx, workID)
	if err != nil || !reflect.DeepEqual(got.Attempts, want.Attempts) {
		t.Fatalf("attempts after the restart = %+v, %v; want %+v", got.Attempts, err, want.Attempts)
	}
}

// TestMigrationElevenOpensADatabaseOfVersionTen: the database is copied before the step, the step only adds, and an attempt
// of version 10 loads as it was with no refusal code.
func TestMigrationElevenOpensADatabaseOfVersionTen(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	path := versionTenDatabase(t, dir)
	store := openStore(t, dir)
	defer closeStore(t, store)
	st, err := store.Load(ctx, "w10")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Attempts) != 1 || st.Attempts[0].FailureReason != work.ReasonInvalidActionOutput || st.Attempts[0].RefusalCode != "" {
		t.Fatalf("the attempt of version 10 loaded as %+v", st.Attempts)
	}
	if schemaVersionOf(t, path) != newestVersion {
		t.Fatalf("schema version = %d, want %d", schemaVersionOf(t, path), newestVersion)
	}
	if schemaVersionOf(t, path+".v10.bak") != 10 {
		t.Fatalf("the copy is at version %d, want 10", schemaVersionOf(t, path+".v10.bak"))
	}
}

// versionTenDatabase builds the database file of the build before this step in dir: the first ten migrations applied and
// one work with an attempt that failed as an invalid action, written with the columns of that time.
func versionTenDatabase(t *testing.T, dir string) string {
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
	if _, err := db.Exec("PRAGMA user_version = 0"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries[:10] {
		body, err := os.ReadFile(filepath.Join("migrations", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(body)); err != nil {
			t.Fatalf("apply %s: %v", e.Name(), err)
		}
	}
	for _, stmt := range []string{
		`INSERT INTO works (id, owner_id, representative_id, config_revision, max_parallel_per_participant, max_attempts, next_seq)
VALUES ('w10', 'owner', 'p1', 'rev', 1, 3, 5)`,
		`INSERT INTO participants (work_id, position, id, agent_id) VALUES ('w10', 0, 'p1', 'agent-1')`,
		`INSERT INTO items (work_id, position, id, author_id, lead_id, assignee_id, addressed_to, parent_id, source_message_id, handover_to,
state, wait_reason, failure_reason, revision, accepted_seq, generation, attempts_used)
VALUES ('w10', 0, 'i1', 'owner', 'p1', 'p1', 'p1', '', '', '', 'ready', '', 'invalid_action_output', 1, 1, 1, 1)`,
		`INSERT INTO attempts (work_id, id, position, item_id, generation, execution_request_id, participant_id, outcome, raw_output, failure_reason)
VALUES ('w10', 'a1', 0, 'i1', 1, 'ex-1', 'p1', 'failed', '{}', 'invalid_action_output')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	return path
}
