package worksqlite_test

import (
	"database/sql"
	"testing"
)

// dropLocalChatTables returns a migration fixture to a schema older than 0056.
func dropLocalChatTables(t *testing.T, db *sql.DB) {
	t.Helper()
	dropAssistantTables(t, db)
	dropLocalDiscussionTables(t, db)
	for _, statement := range []string{
		"ALTER TABLE messages DROP COLUMN source_sheet_id",
		"DROP TRIGGER local_chat_plans_on_grant_delete", "DROP TRIGGER local_chat_plans_on_grant_change", "DROP TRIGGER local_chat_plans_on_roster_change",
		"DROP TABLE local_chat_plan_events", "DROP TABLE local_chat_plan_receipts", "DROP TABLE local_chat_plans",
		"DROP TABLE local_chat_turn_receipts", "DROP TABLE local_chat_ready_turns", "DROP TABLE local_chat_delivery", "DROP TABLE local_chat_messages",
		"DROP TABLE local_chat_grants", "DROP TABLE local_chat_creations", "DROP TABLE local_chat_members", "DROP TABLE local_chats",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}
