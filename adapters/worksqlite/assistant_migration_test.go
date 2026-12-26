package worksqlite_test

import (
	"database/sql"
	"testing"
)

func dropAssistantTables(t *testing.T, db *sql.DB) {
	t.Helper()
	// Undo the added columns and tables before reopening the fixture at the earlier version.
	dropEngineerColumns(t, db)
	var roleTools bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'role_tools')`).Scan(&roleTools); err != nil {
		t.Fatal(err)
	}
	if roleTools {
		if _, err := db.Exec(`ALTER TABLE role_tools DROP COLUMN foreign_command`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`ALTER TABLE results DROP COLUMN to_person; ALTER TABLE work_resource DROP COLUMN result; DROP TABLE work_participant_names; ALTER TABLE items DROP COLUMN retried_generation; ALTER TABLE items DROP COLUMN retried_seq; ALTER TABLE attempt_snapshots DROP COLUMN pressure_from; ALTER TABLE items DROP COLUMN cooperator_retried; ALTER TABLE results DROP COLUMN project_delivery; DROP TABLE work_projects; ALTER TABLE work_roles DROP COLUMN development_step; ALTER TABLE attempt_snapshots DROP COLUMN development;`); err != nil {
		t.Fatal(err)
	}
	dropServiceCodeColumns(t, db)
	for _, name := range []string{
		"assistant_local_claims", "assistant_wakes", "assistant_assignments", "assistant_fences", "assistant_publications", "assistant_steers",
		"assistant_attempts", "assistant_inputs", "assistant_routes", "assistant_work",
	} {
		if _, err := db.Exec("DROP TABLE " + name); err != nil {
			t.Fatal(err)
		}
	}
}

// dropServiceCodeColumns returns a migration fixture to a schema older than 0067: the choice mark and the service code of a question and
// the service code of a peer message are dropped, so the reopened database applies that step again.
func dropServiceCodeColumns(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, statement := range []string{
		"ALTER TABLE questions DROP COLUMN choice", "ALTER TABLE questions DROP COLUMN service_action", "ALTER TABLE questions DROP COLUMN service_params",
		"ALTER TABLE peer_messages DROP COLUMN service_action", "ALTER TABLE peer_messages DROP COLUMN service_params",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}

// dropEngineerColumns returns the fixture to a schema older than 0080, without the columns of 0080 to 0083.
func dropEngineerColumns(t *testing.T, db *sql.DB) {
	t.Helper()
	var calls int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'role_tool_calls'`).Scan(&calls); err != nil {
		t.Fatal(err)
	}
	if calls > 0 { // a fixture older than the tools has dropped the table already
		if _, err := db.Exec(`ALTER TABLE role_tool_calls DROP COLUMN external`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`ALTER TABLE works DROP COLUMN engineer; ALTER TABLE items DROP COLUMN replaces; ALTER TABLE attempt_snapshots DROP COLUMN project_read; ALTER TABLE items DROP COLUMN merge_of; ALTER TABLE items DROP COLUMN merge_pin; ` + dropProjectConditionsSQL + ` ALTER TABLE items DROP COLUMN part_return; ALTER TABLE attempts DROP COLUMN idle_limit; ALTER TABLE attempts DROP COLUMN reconciled_outcome;`); err != nil {
		t.Fatal(err)
	}
}
