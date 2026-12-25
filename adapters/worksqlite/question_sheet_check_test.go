package worksqlite_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// versionFortyFiveDatabase builds the database file of the build before IMPL-078 in dir: the first forty-five migrations applied and one
// work with a question written with the columns of that time.
func versionFortyFiveDatabase(t *testing.T, dir string) string {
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
	for _, e := range entries[:45] {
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
VALUES ('w45', 'owner', 'p1', 'rev', 1, 3, 5)`,
		`INSERT INTO questions (work_id, id, position, item_id, asked_by, text, answer_message_id, addressed_to, to_person, seq, asked_at_ms, options, answered_seq)
VALUES ('w45', 'q-old', 0, 'i1', 'p1', 'old question', '', '', 0, 0, 0, '', 0)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	return path
}

// F16 of the review of IMPL-078: a database at version 45 takes the step, keeps its question with no window, and from then on refuses a window
// the work core would not accept: not JSON, not an object, over its bound, with offered answers, or on a question for a participant.
func TestTheWindowColumnRefusesWhatTheCoreWouldNotAccept(t *testing.T) {
	dir := dataDir(t)
	path := versionFortyFiveDatabase(t, dir)
	closeStore(t, openStore(t, dir))
	if got := schemaVersionOf(t, path); got != newestVersion {
		t.Fatalf("schema version = %d, want %d", got, newestVersion)
	}
	if got := schemaVersionOf(t, path+".v45.bak"); got != 45 {
		t.Fatalf("the copy of the database is at version %d, want 45", got)
	}
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var sheet string
	if err := db.QueryRow("SELECT sheet FROM questions WHERE id = 'q-old'").Scan(&sheet); err != nil || sheet != "" {
		t.Fatalf("the question written before: %q %v", sheet, err)
	}
	insert := func(id, addressedTo string, toPerson int, options, sheet string) error {
		_, err := db.Exec(`INSERT INTO questions (work_id, id, position, item_id, asked_by, text, answer_message_id, addressed_to, to_person, seq, asked_at_ms, options, answered_seq, sheet)
VALUES ('w45', ?, 1, 'i1', 'p1', 'new', '', ?, ?, 0, 0, ?, 0, ?)`, id, addressedTo, toPerson, options, sheet)
		return err
	}
	const window = `{"title":"T","blocks":[{"kind":"question","id":"a","header":"A","text":"?","type":"text","required":true}]}`
	for name, accepted := range map[string]error{
		"a window":                             insert("q-ok", "", 0, "", window),
		"a window on the named representative": insert("q-rep", "p1", 1, "", window),
		"no window":                            insert("q-none", "", 0, "", ""),
	} {
		if accepted != nil {
			t.Errorf("%s was refused: %v", name, accepted)
		}
	}
	for name, err := range map[string]error{
		"not JSON":             insert("q-1", "", 0, "", "not JSON"),
		"an array":             insert("q-2", "", 0, "", `["a"]`),
		"null":                 insert("q-3", "", 0, "", "null"),
		"over its bound":       insert("q-4", "", 0, "", `{"x":"`+strings.Repeat("я", 10240)+`"}`),
		"with offered answers": insert("q-5", "", 0, "[{\"label\":\"a\",\"value\":\"b\"}]", window),
		"for a participant":    insert("q-6", "p2", 0, "", window),
	} {
		if err == nil {
			t.Errorf("%s was taken by the database", name)
		}
	}
	// The bound is the bytes of the text: a window of exactly the bound passes, one byte more does not.
	fill := func(n int) string { return `{"x":"` + strings.Repeat("a", n-len(`{"x":""}`)) + `"}` }
	if err := insert("q-edge", "", 0, "", fill(20480)); err != nil {
		t.Errorf("a window of exactly 20480 bytes: %v", err)
	}
	if err := insert("q-over", "", 0, "", fill(20481)); err == nil {
		t.Error("a window of 20481 bytes was taken")
	}
}
