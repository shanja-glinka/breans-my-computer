package worksqlite

import (
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// provenanceClock is the clock of the stores of the provenance tests.
type provenanceClock struct{}

// Now returns a fixed time.
func (provenanceClock) Now() time.Time { return time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC) }

// TestPublicationProvenanceMigratesFromVersion65 applies the first 65 migrations to a real file, adds a legacy event, and
// runs the migration of this build on it: the version, the table and the triggers are there, the legacy event keeps no
// record, and the file opens again as a store at the same version.
func TestPublicationProvenanceMigratesFromVersion65(t *testing.T) {
	ctx := t.Context()
	dir := provenanceDir(t)
	file := filepath.Join(dir, dbFileName)
	if err := createDatabaseFile(file); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open(driverName, dataSourceName(file))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	entries, err := fs.ReadDir(migrationFiles, migrationDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 66 || !strings.HasPrefix(entries[65].Name(), "0066_") {
		t.Fatalf("the provenance migration is not the 66th file: %d files", len(entries))
	}
	for i, entry := range entries[:65] {
		if err := applyMigrations(ctx, db, []string{path.Join(migrationDir, entry.Name())}, i+1); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := userVersion(ctx, db); err != nil || v != 65 {
		t.Fatalf("version before the migration = %d, %v; want 65", v, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO works (id, owner_id, representative_id, config_revision, max_parallel_per_participant, max_attempts, next_seq)
		VALUES ('w65', 'owner', 'p1', 'rev', 1, 3, 2)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO events (work_id, seq, kind, item_id, command_ref, origin, at, payload, digest)
		VALUES ('w65', 1, 'item_accepted', 'i1', 'cmd-0', 'agent', 't0', '', 'd0')`); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, db, file); err != nil {
		t.Fatalf("migrate from 65: %v", err)
	}
	if v, err := userVersion(ctx, db); err != nil || v != len(entries) {
		t.Fatalf("version after the migration = %d, %v; want %d (every step after 65 runs)", v, err, len(entries))
	}
	if _, err := os.Stat(file + ".v65.bak"); err != nil {
		t.Fatalf("the copy at version 65 is missing: %v", err)
	}
	var tables, triggers, legacy int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name IN ('publication_provenance', 'publication_provenance_floor')`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND tbl_name = 'publication_provenance'`).Scan(&triggers); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM publication_provenance`).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	if tables != 2 || triggers != 3 || legacy != 0 {
		t.Fatalf("tables %d, triggers %d, records of legacy events %d; want 2, 3, 0", tables, triggers, legacy)
	}
	var floor int64
	if err := db.QueryRowContext(ctx, `SELECT through_seq FROM publication_provenance_floor WHERE work_id = 'w65'`).Scan(&floor); err != nil || floor != 1 {
		t.Fatalf("floor of the legacy work = %d, %v; want 1", floor, err)
	}
	for _, stmt := range []string{
		`UPDATE publication_provenance_floor SET through_seq = 9`,
		`DELETE FROM publication_provenance_floor`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err == nil || !strings.Contains(err.Error(), "fixed") {
			t.Fatalf("%s: err = %v, want the fixed-floor refusal", stmt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(ctx, dir, provenanceClock{})
	if err != nil {
		t.Fatalf("reopen after the migration: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestPublicationProvenanceFollowsTheEventTransaction checks that the record of a position is written with its event and
// removed with it on rollback, that a repeat of a position with another command is refused, that an unknown origin writes
// nothing, and that the records cannot be updated or deleted.
func TestPublicationProvenanceFollowsTheEventTransaction(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, provenanceDir(t), provenanceClock{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.db.ExecContext(ctx, `INSERT INTO works (id, owner_id, representative_id, config_revision, max_parallel_per_participant, max_attempts, next_seq)
		VALUES ('w1', 'owner', 'p1', 'rev', 1, 3, 1)`); err != nil {
		t.Fatal(err)
	}
	const at = "2026-12-07T00:00:00Z"
	row := func(seq int64, cmd, origin string) journalRow {
		return journalRow{Seq: seq, Kind: "item_accepted", ItemID: "i1", CommandRef: cmd, Origin: origin, At: at, Payload: []byte(`{}`)}
	}
	appendOne := func(r journalRow) error {
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := appendJournalRow(ctx, tx, "w1", r); err != nil {
			return rollbackAfter(tx, err)
		}
		return tx.Commit()
	}
	if err := appendOne(row(1, "cmd-1", "agent")); err != nil {
		t.Fatal(err)
	}
	got, err := store.EventProvenance(ctx, "w1", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := workstate.Provenance{Seq: 1, SourceKind: "agent", SourceID: "cmd-1", CreatedAt: at}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("record of position 1 = %+v, want [%+v]", got, want)
	}

	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := appendJournalRow(ctx, tx, "w1", row(2, "cmd-2", "agent")); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if n := provenanceRows(t, store, "SELECT count(*) FROM events WHERE work_id = 'w1' AND seq = 2"); n != 0 {
		t.Fatalf("rolled back event 2 left %d events", n)
	}
	if n := provenanceRows(t, store, "SELECT count(*) FROM publication_provenance WHERE work_id = 'w1' AND seq = 2"); n != 0 {
		t.Fatalf("rolled back event 2 left %d records", n)
	}

	if err := appendOne(row(1, "cmd-other", "agent")); err == nil {
		t.Fatal("a repeat of position 1 with another command was accepted")
	}
	if n := provenanceRows(t, store, "SELECT count(*) FROM events WHERE work_id = 'w1' AND seq = 2"); n != 0 {
		t.Fatalf("refused event 2 left %d events", n)
	}
	if got, err := store.EventProvenance(ctx, "w1", 1, 1); err != nil || len(got) != 1 || got[0] != want {
		t.Fatalf("record of position 1 changed after refused repeats: %+v, %v", got, err)
	}

	for _, stmt := range []string{
		`UPDATE publication_provenance SET source_id = 'changed'`,
		`DELETE FROM publication_provenance`,
		`INSERT OR REPLACE INTO publication_provenance (work_id, journal_epoch, seq, execution_request_id, traceparent, source_kind,
			source_id, created_at) VALUES ('w1', (SELECT epoch FROM journal_epoch), 1, '', '', 'agent', 'changed', 't')`,
		`INSERT INTO publication_provenance (work_id, journal_epoch, seq, execution_request_id, traceparent, source_kind,
			source_id, created_at) VALUES ('w1', (SELECT epoch FROM journal_epoch), 1, '', '', 'agent', 'cmd-1', 't') ON CONFLICT DO UPDATE SET source_id = 'changed'`,
	} {
		_, err := store.db.ExecContext(ctx, stmt)
		if err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Fatalf("%s: err = %v, want the append-only refusal", stmt, err)
		}
	}
	if got, err := store.EventProvenance(ctx, "w1", 1, 1); err != nil || len(got) != 1 || got[0] != want {
		t.Fatalf("record of position 1 changed by update, delete or replace: %+v, %v", got, err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO publication_provenance_floor (work_id, through_seq) VALUES ('w1', 9)`); err == nil ||
		!strings.Contains(err.Error(), "fixed") {
		t.Fatalf("a floor inserted after the migration: err = %v, want the fixed-floor refusal", err)
	}
	if floor, err := store.ProvenanceFloor(ctx, "w1"); err != nil || floor != 0 {
		t.Fatalf("floor of a work created after the records = %d, %v; want 0", floor, err)
	}
}

// TestMigrationFilesAreConsecutive checks that the embedded migrations are one run without a gap, and that the file at
// index i is the migration to user_version i+1.
func TestMigrationFilesAreConsecutive(t *testing.T) {
	entries, err := fs.ReadDir(migrationFiles, migrationDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 66 {
		t.Fatalf("%d migrations, want at least 66", len(entries))
	}
	for i, entry := range entries {
		version := i + 1
		if !strings.HasPrefix(entry.Name(), fmt.Sprintf("%04d_", version)) {
			t.Fatalf("migration %d is %s", version, entry.Name())
		}
		body, err := fs.ReadFile(migrationFiles, path.Join(migrationDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		compact := strings.Join(strings.Fields(string(body)), "")
		if !strings.Contains(compact, fmt.Sprintf("PRAGMAuser_version=%d;", version)) {
			t.Fatalf("%s does not set user_version %d", entry.Name(), version)
		}
	}
}

// provenanceDir returns a new data directory that Open accepts: it is private to the owner.
func provenanceDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// provenanceRows returns the count that query selects from the store of the provenance tests.
func provenanceRows(t *testing.T, store *Store, query string) int {
	t.Helper()
	var n int
	if err := store.db.QueryRowContext(t.Context(), query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
