package worksqlite_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// coopState returns a registered state that uses every field the cooperation of IMPL-067 10B added: the kinds and the
// cursor of the participants, the kinds and links of the items, the addressee of a question, a message between
// participants, the time of an attempt and the schema kind and inbox position of its snapshot, and the new limits.
func coopState() work.State {
	st := sampleState()
	st.Work.Limits.InboxTurnsPerHour, st.Work.Limits.ReconsiderMinMs = 4, 30_000
	st.Work.Limits.ReconsiderMaxMs, st.Work.Limits.ContinuesPerItem = 7_200_000, 9
	st.Work.Participants = append(st.Work.Participants, work.Participant{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator, InboxCursor: 14})
	st.Work.Participants[0].InboxCursor = 12
	st.Items[1].Kind, st.Items[1].Continues = work.ItemKindInbox, 3
	st.Items[1].WaitReason, st.Items[1].Condition, st.Items[1].ReconsiderAtMs = work.WaitCondition, "CI is green", 1_700_000_000_000
	st.Items[2].RequestMessageID = "pm-1"
	st.Attempts[1].StartedAtMs = 1_699_999_000_000
	st.Attempts[1].Outcome = work.OutcomeContinued
	st.Attempts[1].Snapshot = work.Snapshot{ConfigRevision: "rev-7", Schema: true, SchemaKind: work.SchemaKindV2, InboxUpTo: 13, Context: "ctx"}
	st.Questions[0].AddressedTo, st.Questions[0].ToPerson, st.Questions[0].Seq = "p1", true, 13
	st.PeerMessages = []work.PeerMessage{
		{ID: "pm-1", From: "p2", To: "p1", Kind: work.PeerRequest, Text: "please look", ItemID: "i2", Seq: 13},
		{ID: "pm-2", From: "p1", To: "p2", Kind: work.PeerAnswer, Text: "done", ItemID: "i1", ReplyTo: "pm-1", QuestionID: "q1", Seq: 14},
	}
	return st
}

// TestCooperationFieldsRoundTrip keeps every new field through a write, a load and a reopen of the database.
func TestCooperationFieldsRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := coopState()
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, sampleEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, want) {
		t.Fatalf("load returned\n%+v\nwant\n%+v", loaded, want)
	}
	closeStore(t, store)
	reopened := openStore(t, dir)
	defer closeStore(t, reopened)
	again, err := reopened.Load(ctx, workID)
	if err != nil || !reflect.DeepEqual(again, want) {
		t.Fatalf("reload after reopen: %v\n%+v", err, again)
	}
}

// TestInboxCursorIsWrittenOnItsOwn: the cursor moves while the participants stay equal as a configuration, and the move is
// stored; a message between participants is written once and a changed one is refused.
func TestInboxCursorIsWrittenOnItsOwn(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	first := coopState()
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(first, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	next := coopState()
	next.Work.Participants = append([]work.Participant(nil), next.Work.Participants...)
	next.Work.Participants[1].InboxCursor = 14
	next.NextSeq = 13
	ev := []work.Event{{Seq: 12, Kind: work.EventItemContinued, ItemID: "i1", CommandRef: "cmd-2", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(next, ev, nil)); err != nil {
		t.Fatal(err)
	}
	loaded, _ := store.Load(ctx, workID)
	if loaded.Work.Participants[1].InboxCursor != 14 {
		t.Fatalf("cursor = %d, want 14", loaded.Work.Participants[1].InboxCursor)
	}

	changed := coopState()
	changed.Work.Participants[1].InboxCursor = 14
	changed.PeerMessages[0].Text = "rewritten"
	changed.NextSeq = 14
	ev = []work.Event{{Seq: 13, Kind: work.EventItemContinued, ItemID: "i1", CommandRef: "cmd-3", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, workID, "cmd-3", "fp-3", fixedTransition(changed, ev, nil)); err == nil {
		t.Fatal("a rewritten peer message was stored")
	}
}

// TestCoopFlagIsSetByItsOwnStatementAndSurvivesANewRevision: SetCoop records the announcement of Core for the work and
// no write of a configuration clears it, so a new revision registered with Coop unset keeps it.
func TestCoopFlagIsSetByItsOwnStatementAndSurvivesANewRevision(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	registerSample(t, store)
	if st, _ := store.Load(ctx, workID); st.Work.Coop {
		t.Fatal("a new work has the cooperation of Core")
	}
	if err := store.SetCoop(ctx, workID); err != nil {
		t.Fatal(err)
	}
	if err := store.SetCoop(ctx, workID); err != nil {
		t.Fatalf("a repeated SetCoop: %v", err)
	}
	if err := store.SetCoop(ctx, "unregistered"); err != nil {
		t.Fatalf("SetCoop of an unregistered work: %v", err)
	}
	if err := store.SetCoop(ctx, ""); err == nil {
		t.Fatal("SetCoop without a work id")
	}
	st, _ := store.Load(ctx, workID)
	if !st.Work.Coop {
		t.Fatal("SetCoop did not record the cooperation")
	}
	next := st
	next.Work.ConfigRevision, next.Work.Coop = "rev-8", false
	next.NextSeq++
	ev := []work.Event{{Seq: st.NextSeq, Kind: work.EventWorkReconfigured, CommandRef: "cmd-2", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(next, ev, nil)); err != nil {
		t.Fatal(err)
	}
	after, _ := store.Load(ctx, workID)
	if after.Work.ConfigRevision != "rev-8" || !after.Work.Coop {
		t.Fatalf("after a new revision: revision %q coop %v, want rev-8 with the cooperation kept", after.Work.ConfigRevision, after.Work.Coop)
	}
}

// versionFiveDatabase builds the database file of a build before this step in dir: the first five migrations applied and
// one work written with the columns of that time. It returns the path of the file.
func versionFiveDatabase(t *testing.T, dir string) string {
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
	if err := db.Ping(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 0"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"0001_init", "0002_projection", "0003_roles", "0004_folder_salt", "0005_creations"} {
		body, err := os.ReadFile(filepath.Join("migrations", name+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	for _, stmt := range []string{
		`INSERT INTO works (id, owner_id, representative_id, config_revision, max_parallel_per_participant, max_attempts, next_seq) VALUES ('w5', 'owner', 'p1', 'rev', 1, 3, 3)`,
		`INSERT INTO participants (work_id, position, id, agent_id) VALUES ('w5', 0, 'p1', 'agent-1')`,
		`INSERT INTO items (work_id, id, position, author_id, lead_id, assignee_id, addressed_to, parent_id, source_message_id, handover_to, state, wait_reason, failure_reason, revision, accepted_seq, generation, attempts_used)
VALUES ('w5', 'i1', 0, 'owner', 'p1', 'p1', 'p1', '', 'm1', '', 'waiting', 'question', '', 3, 1, 1, 1)`,
		`INSERT INTO item_goals (work_id, item_id, goal) VALUES ('w5', 'i1', 'old goal')`,
		`INSERT INTO attempts (work_id, id, position, item_id, generation, execution_request_id, participant_id, outcome) VALUES ('w5', 'a1', 0, 'i1', 1, 'ex-1', 'p1', 'suspended')`,
		`INSERT INTO attempt_snapshots (work_id, attempt_id, config_revision, role, with_schema, context) VALUES ('w5', 'a1', 'rev', '', 0, '')`,
		`INSERT INTO questions (work_id, id, position, item_id, asked_by, text, answer_message_id) VALUES ('w5', 'q1', 0, 'i1', 'p1', 'which?', '')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	return path
}

// TestMigrationSixOpensADatabaseOfVersionFive: the database of a build before cooperation is copied before the step, the
// step adds only, the old work loads with every new field at its zero, and the work can then take the new fields.
func TestMigrationSixOpensADatabaseOfVersionFive(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	path := versionFiveDatabase(t, dir)
	store := openStore(t, dir)
	defer closeStore(t, store)

	st, err := store.Load(ctx, "w5")
	if err != nil {
		t.Fatal(err)
	}
	it := st.Items[0]
	if st.Work.Coop || st.Work.Limits.InboxTurnsPerHour != 0 || st.Work.Participants[0].Kind != "" || st.Work.Participants[0].InboxCursor != 0 ||
		it.Kind != "" || it.Continues != 0 || it.Condition != "" || it.ReconsiderAtMs != 0 || it.Goal != "old goal" ||
		st.Questions[0].AddressedTo != "" || st.Questions[0].Seq != 0 || st.Attempts[0].StartedAtMs != 0 ||
		st.Attempts[0].Snapshot.SchemaKind != "" || st.Attempts[0].Snapshot.InboxUpTo != 0 || len(st.PeerMessages) != 0 {
		t.Fatalf("a work of version 5 loaded with new values: %+v", st)
	}

	bak := path + ".v5.bak"
	info, err := os.Stat(bak)
	if err != nil {
		t.Fatalf("no copy of the database before the step: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("the copy has mode %o, want 600", info.Mode().Perm())
	}
	copyDB, err := sql.Open("sqlite3", "file:"+bak+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = copyDB.Close() }()
	var version, columns int
	if err := copyDB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 5 {
		t.Fatalf("the copy is at version %d (%v), want 5", version, err)
	}
	if err := copyDB.QueryRow("SELECT COUNT(*) FROM pragma_table_info('items') WHERE name = 'kind'").Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("the copy already has the new columns (%d, %v)", columns, err)
	}

	// An outcome the old build never wrote is stored: attempts.outcome has no CHECK to extend.
	st.Attempts[0].Outcome = work.OutcomeContinued
	st.Items[0].Kind = work.ItemKindInbox
	st.NextSeq++
	ev := []work.Event{{Seq: st.NextSeq - 1, Kind: work.EventItemContinued, ItemID: "i1", CommandRef: "c", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, "w5", "cmd-new", "fp", fixedTransition(st, ev, nil)); err != nil {
		t.Fatalf("write with new fields: %v", err)
	}
}

// TestMigrationSixSkipsACopyOfAFreshDatabase: a new database has nothing to copy.
func TestMigrationSixSkipsACopyOfAFreshDatabase(t *testing.T) {
	fresh := dataDir(t)
	closeStore(t, openStore(t, fresh))
	if matches, _ := filepath.Glob(filepath.Join(fresh, "work.db.v*")); len(matches) != 0 {
		t.Fatalf("a fresh database was copied: %v", matches)
	}
}

// schemaVersionOf reads user_version of the database file without opening it as a store.
func schemaVersionOf(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestMigrationSixKeepsACompleteEarlierCopyAndRefusesAnUnusableOne (F2): a copy of the right version that is already there
// is kept byte for byte and the migration goes on. A file that is no copy, whether cut short or of another version,
// stops the migration before it changes anything, and is not replaced.
func TestMigrationSixKeepsACompleteEarlierCopyAndRefusesAnUnusableOne(t *testing.T) {
	// A complete earlier copy.
	dir := dataDir(t)
	path := versionFiveDatabase(t, dir)
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".v5.bak", good, 0o600); err != nil {
		t.Fatal(err)
	}
	closeStore(t, openStore(t, dir))
	if got, _ := os.ReadFile(path + ".v5.bak"); string(got) != string(good) {
		t.Fatal("a complete earlier copy was replaced")
	}
	if schemaVersionOf(t, path) != newestVersion { // the newest step; 0006 and every later step follow the copied version 5 directly
		t.Fatal("the migration did not run behind a complete copy")
	}

	// Unusable ones: a prefix of a database (an interrupted copy that reached its final name) and a foreign file.
	for name, content := range map[string][]byte{
		"cut short": good[:len(good)/2],
		"foreign":   []byte("an earlier copy"),
	} {
		t.Run(name, func(t *testing.T) {
			dir := dataDir(t)
			path := versionFiveDatabase(t, dir)
			if err := os.WriteFile(path+".v5.bak", content, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := worksqlite.Open(context.Background(), dir, testClock()); err == nil {
				t.Fatal("the migration ran behind an unusable copy")
			}
			if schemaVersionOf(t, path) != 5 {
				t.Fatal("the database was migrated although its copy is unusable")
			}
			if got, _ := os.ReadFile(path + ".v5.bak"); string(got) != string(content) {
				t.Fatal("the unusable copy was replaced")
			}
		})
	}
}

// TestMigrationSixIgnoresTheLeftoverOfAnInterruptedCopy (F2): a temporary file an interrupted copy left is never taken for
// the copy; the next start writes a complete copy of its own and publishes it by rename.
func TestMigrationSixIgnoresTheLeftoverOfAnInterruptedCopy(t *testing.T) {
	dir := dataDir(t)
	path := versionFiveDatabase(t, dir)
	if err := os.WriteFile(path+".v5.bak.tmp", []byte("half a copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	closeStore(t, openStore(t, dir))
	if schemaVersionOf(t, path+".v5.bak") != 5 {
		t.Fatal("the published copy is not a database of version 5")
	}
	if _, err := os.Stat(path + ".v5.bak.tmp"); err == nil {
		t.Fatal("the temporary file was not consumed by the rename")
	}
}

// TestFilesOutFlagIsSetByItsOwnStatementAndSurvivesANewRevision: SetFilesOut records that Core announced the files of agents for the work, a
// repeat changes nothing, and a configuration written with the flag unset does not clear it.
func TestFilesOutFlagIsSetByItsOwnStatementAndSurvivesANewRevision(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	registerSample(t, store)
	if st, _ := store.Load(ctx, workID); st.Work.FilesOut {
		t.Fatal("a new work has the files of agents of Core")
	}
	for range 2 {
		if err := store.SetFilesOut(ctx, workID); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetFilesOut(ctx, ""); err == nil {
		t.Fatal("SetFilesOut without a work id")
	}
	st, _ := store.Load(ctx, workID)
	if !st.Work.FilesOut {
		t.Fatal("SetFilesOut did not record the announcement")
	}
	next := st
	next.Work.ConfigRevision, next.Work.FilesOut = "rev-9", false
	next.NextSeq++
	ev := []work.Event{{Seq: st.NextSeq, Kind: work.EventWorkReconfigured, CommandRef: "cmd-3", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, workID, "cmd-3", "fp-3", fixedTransition(next, ev, nil)); err != nil {
		t.Fatal(err)
	}
	if after, _ := store.Load(ctx, workID); after.Work.ConfigRevision != "rev-9" || !after.Work.FilesOut {
		t.Fatalf("after a new revision: %q, files out %v", after.Work.ConfigRevision, after.Work.FilesOut)
	}
}
