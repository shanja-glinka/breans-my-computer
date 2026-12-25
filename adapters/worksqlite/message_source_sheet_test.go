package worksqlite_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestSourceSheetMigrationKeepsOldAnswersAndRoundTripsNewOwnerForm(t *testing.T) {
	dir := dataDir(t)
	store := openStore(t, dir)
	sample := sampleState()
	sample.Questions[0].ToPerson = true
	sample.Questions[0].Sheet = `{"title":"Choose","blocks":[{"kind":"question","id":"period","header":"Period","text":"Which period?","type":"text"}]}`
	if _, _, err := store.Apply(t.Context(), workID, "prepare-legacy", "fp-legacy", fixedTransition(sample, sampleEvents(), sampleOutgoing())); err != nil {
		t.Fatal(err)
	}
	closeStore(t, store)

	path := filepath.Join(dir, "work.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	// The schema of version 60 has none of the columns that versions 61 to 63 add: the source sheet of a message, the relay sheet of a
	// question and the run of an attempt. Each one is dropped, so the reopened database applies those steps again.
	dropAssistantTables(t, db)
	_, downgradeErr := db.Exec("DROP TABLE IF EXISTS journal_epoch; DROP TABLE IF EXISTS publication_provenance_floor; DROP TABLE IF EXISTS publication_provenance; ALTER TABLE messages DROP COLUMN source_sheet_id; ALTER TABLE questions DROP COLUMN relay_sheet; ALTER TABLE attempts DROP COLUMN run_id; ALTER TABLE outbox DROP COLUMN accepted; ALTER TABLE role_tool_calls DROP COLUMN peer; PRAGMA user_version=60;")
	closeErr := db.Close()
	if downgradeErr != nil || closeErr != nil {
		t.Fatalf("could not construct previous SQLite schema: %v, %v", downgradeErr, closeErr)
	}
	store = openStore(t, dir)
	legacy, err := store.Load(t.Context(), workID)
	if err != nil || len(legacy.Messages) != 3 || legacy.Messages[2].SourceSheetID != "" || legacy.Messages[2].ReplyToQuestionID != "q2" {
		t.Fatalf("legacy answer was promoted or lost: %v", err)
	}
	if got := schemaVersionOf(t, path); got != newestVersion {
		t.Fatalf("schema version = %d, want %d", got, newestVersion)
	}
	cmd := work.AnswerInput{
		CommandRef: "site:answer-after-migration", Origin: threadcore.OriginHuman, QuestionID: "q1",
		AnswerMessageID: "owner-form-answer", AuthorID: sample.Work.OwnerID, Text: "owner approval", SourceSheetID: "q1",
	}
	if _, _, err := store.Apply(t.Context(), workID, cmd.CommandRef, "fp-answer", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.Answer(cmd)
	}); err != nil {
		t.Fatal(err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	saved, err := store.Load(t.Context(), workID)
	if err != nil || len(saved.Messages) != 4 {
		t.Fatalf("could not load accepted answer: %v", err)
	}
	form := saved.Messages[3]
	if form.ID != cmd.AnswerMessageID || form.SourceSheetID != cmd.QuestionID || form.ReplyToQuestionID != cmd.QuestionID ||
		form.AuthorID != cmd.AuthorID || saved.Messages[2].SourceSheetID != "" {
		t.Fatalf("unexpected migrated message provenance: %+v", form)
	}
}
