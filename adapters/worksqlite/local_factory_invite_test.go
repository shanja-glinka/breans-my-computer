package worksqlite

import (
	"database/sql"
	"io/fs"
	"path"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

func TestFactoryInvitationMigrationKeepsExistingCreationReceipts(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	entries, err := fs.ReadDir(migrationFiles, migrationDir)
	if err != nil {
		t.Fatal(err)
	}
	const previousVersion = 52
	if len(entries) <= previousVersion {
		t.Fatal("local invitation migration is missing")
	}
	for i, entry := range entries[:previousVersion] {
		if err := applyMigrations(ctx, db, []string{path.Join(migrationDir, entry.Name())}, i+1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `PRAGMA foreign_keys = ON;
		INSERT INTO works (id, owner_id, representative_id, config_revision, max_parallel_per_participant, max_attempts, next_seq)
		VALUES ('source', 'owner', 'creator', 'v1', 1, 1, 1);
		INSERT INTO local_factory_receipts (source_work_id, owner_id, participant_id, agent_id, command_id, kind, fingerprint, created_id)
		VALUES ('source', 'owner', 'creator', 'creator-agent', 'create-work', 'work', 'old-fingerprint', 'child-work')`); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, db, ""); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	draft := workstate.LocalFactoryDraft{Kind: workstate.FactoryWork, Fingerprint: "old-fingerprint"}
	key := []any{"source", "owner", "creator", "creator-agent", "create-work"}
	receipt, found, err := readLocalCreation(ctx, tx, key, draft)
	if err != nil || !found || !receipt.Replayed || receipt.ID != "child-work" || receipt.ConfigRevision != "" {
		t.Fatalf("old factory receipt changed during schema migration: %+v, %v, %v", receipt, found, err)
	}
}
