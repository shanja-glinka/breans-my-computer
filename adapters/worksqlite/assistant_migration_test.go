package worksqlite_test

import (
	"database/sql"
	"testing"
)

func dropAssistantTables(t *testing.T, db *sql.DB) {
	t.Helper()
	// The fixture starts at the latest schema. Undo migrations 0076, 0075, 0073, 0072 and 0071 before reopening it.
	if _, err := db.Exec(`ALTER TABLE work_resource DROP COLUMN result; DROP TABLE work_participant_names; ALTER TABLE items DROP COLUMN retried_generation; ALTER TABLE items DROP COLUMN retried_seq; ALTER TABLE attempt_snapshots DROP COLUMN pressure_from; ALTER TABLE items DROP COLUMN cooperator_retried; ALTER TABLE results DROP COLUMN project_delivery; DROP TABLE work_projects; ALTER TABLE work_roles DROP COLUMN development_step; ALTER TABLE attempt_snapshots DROP COLUMN development;`); err != nil {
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
