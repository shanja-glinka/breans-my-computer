package worksqlite

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/telemetry"
)

// openEpochStore opens a store of its own data directory for the journal epoch tests and closes it at the end of the test.
func openEpochStore(t *testing.T, dir string) *Store {
	t.Helper()
	store, err := Open(t.Context(), dir, provenanceClock{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// insertEpochWork inserts the work w1 that the journal tests append to.
func insertEpochWork(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.db.ExecContext(t.Context(), `INSERT INTO works (id, owner_id, representative_id, config_revision, max_parallel_per_participant, max_attempts, next_seq)
		VALUES ('w1', 'owner', 'p1', 'rev', 1, 3, 1)`); err != nil {
		t.Fatal(err)
	}
}

// appendEpochEvent appends the journal event seq of work w1 in its own transaction, under ctx.
func appendEpochEvent(ctx context.Context, t *testing.T, store *Store, seq int64, cmd string) {
	t.Helper()
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	row := journalRow{Seq: seq, Kind: "item_accepted", ItemID: "i1", CommandRef: cmd, Origin: "agent", At: "2026-12-07T00:00:00Z", Payload: []byte(`{}`)}
	if err := appendJournalRow(ctx, tx, "w1", row); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// TestJournalEpochIsPerDatabase checks that two databases created apart carry different journal epochs, each at least 1.
func TestJournalEpochIsPerDatabase(t *testing.T) {
	first := openEpochStore(t, provenanceDir(t))
	second := openEpochStore(t, provenanceDir(t))
	a, err := journalEpochOf(t.Context(), first.db)
	if err != nil {
		t.Fatal(err)
	}
	b, err := journalEpochOf(t.Context(), second.db)
	if err != nil {
		t.Fatal(err)
	}
	if a < 1 || b < 1 || a == b {
		t.Fatalf("journal epochs %d and %d: want two different epochs of at least 1", a, b)
	}
}

// TestJournalEpochSurvivesReopen checks that a database keeps its journal epoch when it is opened again, and that the epoch
// row is fixed.
func TestJournalEpochSurvivesReopen(t *testing.T) {
	ctx := t.Context()
	dir := provenanceDir(t)
	store, err := Open(ctx, dir, provenanceClock{})
	if err != nil {
		t.Fatal(err)
	}
	before, err := journalEpochOf(ctx, store.db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE journal_epoch SET epoch = epoch + 1`); err == nil {
		t.Fatal("an update of journal_epoch was accepted: the epoch must be fixed")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openEpochStore(t, dir)
	after, err := journalEpochOf(ctx, reopened.db)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("journal epoch after reopen = %d, want %d", after, before)
	}
}

// TestProvenanceCarriesTheAppendTraceparent checks that the record of an event written under a span carries the traceparent of
// that span, and that the record of an event written without a span carries none.
func TestProvenanceCarriesTheAppendTraceparent(t *testing.T) {
	store := openEpochStore(t, provenanceDir(t))
	insertEpochWork(t, store)
	const parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	traced := telemetry.ContinueTraceparent(t.Context(), parent)
	want := telemetry.Traceparent(traced)
	if !strings.Contains(want, "4bf92f3577b34da6a3ce929d0e0e4736") {
		t.Fatalf("traceparent of the span = %q, want the trace of %q", want, parent)
	}
	appendEpochEvent(traced, t, store, 1, "cmd-1")
	appendEpochEvent(t.Context(), t, store, 2, "cmd-2")
	got, err := store.EventProvenance(t.Context(), "w1", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].TraceParent != want || got[1].TraceParent != "" {
		t.Fatalf("provenance traceparents = %+v, want %q then empty", got, want)
	}
}

// TestJournalEpochOfExistingJournalIsOne checks the step from 68 to 69 on a database that already holds journal events: the
// migration keeps epoch 1, the value those events were keyed by, and the file opens again at the newest version.
func TestJournalEpochOfExistingJournalIsOne(t *testing.T) {
	ctx := t.Context()
	dir := provenanceDir(t)
	store, err := Open(ctx, dir, provenanceClock{})
	if err != nil {
		t.Fatal(err)
	}
	insertEpochWork(t, store)
	appendEpochEvent(ctx, t, store, 1, "cmd-1")
	// Undo the added columns and tables before reopening the fixture at the earlier version.
	if _, err := store.db.ExecContext(ctx, `DROP TABLE file_transcripts; ALTER TABLE message_files DROP COLUMN voice_own; ALTER TABLE message_files DROP COLUMN voice_duration_ms; DROP TABLE work_team_trials; DROP TABLE project_choices; ALTER TABLE role_tools DROP COLUMN foreign_command`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE role_tool_calls DROP COLUMN external; ALTER TABLE items DROP COLUMN merge_of; ALTER TABLE items DROP COLUMN merge_pin; DROP INDEX project_condition_scope; ALTER TABLE work_creations DROP COLUMN project_source; ALTER TABLE works DROP COLUMN project_memory; ALTER TABLE work_decisions DROP COLUMN kind; ALTER TABLE work_decisions DROP COLUMN condition_key; ALTER TABLE work_decisions DROP COLUMN basis; ALTER TABLE work_decisions DROP COLUMN quote; ALTER TABLE work_decisions DROP COLUMN source_work_id; ALTER TABLE work_decisions DROP COLUMN source_title; ALTER TABLE work_decisions DROP COLUMN owner_id; ALTER TABLE work_decisions DROP COLUMN roots; ALTER TABLE work_decisions DROP COLUMN removed_by; ALTER TABLE items DROP COLUMN part_return; ALTER TABLE attempts DROP COLUMN idle_limit; ALTER TABLE attempts DROP COLUMN reconciled_outcome; ALTER TABLE works DROP COLUMN engineer; ALTER TABLE items DROP COLUMN replaces; ALTER TABLE attempt_snapshots DROP COLUMN project_read; ALTER TABLE results DROP COLUMN to_person; ALTER TABLE work_resource DROP COLUMN result; DROP TABLE work_participant_names; ALTER TABLE items DROP COLUMN retried_generation; ALTER TABLE items DROP COLUMN retried_seq; ALTER TABLE attempt_snapshots DROP COLUMN pressure_from; ALTER TABLE items DROP COLUMN cooperator_retried; ALTER TABLE results DROP COLUMN project_delivery; DROP TABLE work_projects; ALTER TABLE work_roles DROP COLUMN development_step; ALTER TABLE attempt_snapshots DROP COLUMN development;`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `DROP TABLE journal_epoch; DROP TRIGGER publication_provenance_no_update; DROP TRIGGER publication_provenance_no_delete; DROP TRIGGER publication_provenance_no_replace; DROP TRIGGER publication_provenance_floor_fixed_insert; DROP TRIGGER publication_provenance_floor_fixed_update; DROP TRIGGER publication_provenance_floor_fixed_delete; ALTER TABLE publication_provenance RENAME TO f5_publication_provenance; ALTER TABLE publication_provenance_floor RENAME TO f5_publication_provenance_floor; PRAGMA user_version = 68`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openEpochStore(t, dir)
	epoch, err := journalEpochOf(ctx, reopened.db)
	if err != nil {
		t.Fatal(err)
	}
	if epoch != 1 {
		t.Fatalf("journal epoch of a database with events = %d, want 1", epoch)
	}
	got, err := userVersion(ctx, reopened.db)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := fs.ReadDir(migrationFiles, migrationDir)
	if err != nil {
		t.Fatal(err)
	}
	if want := len(entries); got != want {
		t.Fatalf("schema version = %d, want %d", got, want)
	}
}
