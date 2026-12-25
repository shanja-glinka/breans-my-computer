package worksqlite_test

import (
	"database/sql"
	"testing"
)

func dropLocalDiscussionTables(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, name := range []string{
		"local_discussion_receipts", "local_discussion_plan_claims", "local_discussion_plans", "local_discussion_positions",
		"local_discussion_tasks", "local_discussion_messages", "local_discussion_cycles",
		"local_discussion_members", "local_discussions",
	} {
		if _, err := db.Exec("DROP TABLE " + name); err != nil {
			t.Fatal(err)
		}
	}
}
