package worksqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// execRaw runs the statements one by one on a second connection to the database file in dir.
func execRaw(t *testing.T, dir string, statements ...string) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, "work.db")+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatalf("open raw database: %v", err)
	}
	defer func() { _ = db.Close() }()
	for _, s := range statements {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("exec %q: %v", s, err)
		}
	}
}

// installRewriteLog creates rewrite_log and triggers that record every UPDATE of a text
// that is written once. The column lists name only the write-once columns, so a
// trigger fires only when the store writes one of them.
func installRewriteLog(t *testing.T, dir string) {
	t.Helper()
	execRaw(t, dir,
		`CREATE TABLE rewrite_log (what TEXT NOT NULL)`,
		`CREATE TRIGGER log_goal_update AFTER UPDATE ON item_goals
BEGIN INSERT INTO rewrite_log (what) VALUES ('goal'); END`,
		`CREATE TRIGGER log_message_text_update AFTER UPDATE OF author_id, addressed_to, reply_to_question_id, text, seq, position ON messages
BEGIN INSERT INTO rewrite_log (what) VALUES ('message'); END`,
		`CREATE TRIGGER log_question_text_update AFTER UPDATE OF asked_by, item_id, text, position ON questions
BEGIN INSERT INTO rewrite_log (what) VALUES ('question'); END`,
		`CREATE TRIGGER log_result_update AFTER UPDATE ON results
BEGIN INSERT INTO rewrite_log (what) VALUES ('result'); END`,
		`CREATE TRIGGER log_evidence_update AFTER UPDATE ON result_evidence
BEGIN INSERT INTO rewrite_log (what) VALUES ('evidence'); END`,
	)
}

// TestChangedItemDoesNotRewriteWriteOnceTexts runs a Schedule-like command that changes an
// item, links a message to it and answers a question, and checks that no goal, message
// text, question text, result or evidence row was rewritten. A positive control shows
// that the triggers fire on a real rewrite of the same rows.
func TestChangedItemDoesNotRewriteWriteOnceTexts(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	installRewriteLog(t, dir)

	want := sampleState()
	want.Items[0].State = work.ItemRunning
	want.Items[0].Revision++
	want.Items[0].Attempts++
	want.Messages[2].ItemID = "i1"
	want.Messages[2].NeedsClarification = true
	want.Questions[0].AnswerMessageID = "m2"
	want.NextSeq = 13
	events := []work.Event{{Seq: 12, Kind: work.EventItemStarted, ItemID: "i1", CommandRef: "cmd-2", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(want, events, nil)); err != nil {
		t.Fatalf("schedule-like command: %v", err)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM rewrite_log"); n != 0 {
		t.Fatalf("write-once texts were rewritten %d times", n)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !reflect.DeepEqual(loaded, want) {
		t.Fatalf("loaded %+v, want %+v", loaded, want)
	}

	execRaw(t, dir,
		`UPDATE item_goals SET goal = goal WHERE item_id = 'i1'`,
		`UPDATE messages SET text = text WHERE id = 'm1'`,
	)
	if n := countRows(t, dir, "SELECT COUNT(*) FROM rewrite_log"); n != 2 {
		t.Fatalf("positive control logged %d rewrites, want 2", n)
	}
	closeStore(t, store)
}

// TestImmutableTextChangesAreRefused checks that a change to a goal, a message text, a
// question text or a result text is a contract error, not a domain refusal, and that
// nothing is written.
func TestImmutableTextChangesAreRefused(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	registerSample(t, store)

	goal := sampleState()
	goal.Items[0].Goal = "rewritten goal"
	message := sampleState()
	message.Messages[0].Text = "edited message"
	question := sampleState()
	question.Questions[1].Text = "edited question"
	result := sampleState()
	result.Attempts[1].Result.Text = "edited answer"

	cases := []struct {
		name  string
		state work.State
	}{
		{"goal", goal},
		{"message", message},
		{"question", question},
		{"result", result},
	}
	for _, c := range cases {
		_, _, err := store.Apply(ctx, workID, "cmd-"+c.name, "fp-"+c.name, fixedTransition(c.state, nil, nil))
		if err == nil {
			t.Fatalf("a changed %s was accepted", c.name)
		}
		if _, refusal := workstate.RefusalCode(err); refusal {
			t.Fatalf("a changed %s was a domain refusal (%v); it must be a contract error", c.name, err)
		}
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil || !reflect.DeepEqual(loaded, sampleState()) {
		t.Fatalf("state after refused changes = %+v, err %v; want the sample", loaded, err)
	}
	closeStore(t, store)
}

// TestWorksListsRegisteredWorksInOrder checks the catalog that the runtime reads after a restart.
func TestWorksListsRegisteredWorksInOrder(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	if got, err := store.Works(ctx); err != nil || len(got) != 0 {
		t.Fatalf("works of an empty store = %v, err %v", got, err)
	}
	registerSample(t, store)
	other := work.State{
		Work: work.Work{
			ID: "work-0", OwnerID: "owner", RepresentativeID: "p1", ConfigRevision: "rev-1",
			Participants: []work.Participant{{ID: "p1", AgentID: "agent-1"}},
			Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1},
		},
		NextSeq: 2,
	}
	otherEvents := []work.Event{{Seq: 1, Kind: work.EventWorkRegistered, CommandRef: "reg-0", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, "work-0", "reg-0", "fp-reg-0", fixedTransition(other, otherEvents, nil)); err != nil {
		t.Fatalf("register work-0: %v", err)
	}
	got, err := store.Works(ctx)
	if err != nil || !reflect.DeepEqual(got, []string{"work-0", workID}) {
		t.Fatalf("works = %v, err %v; want work-0 then work-1", got, err)
	}
	closeStore(t, store)
}

// TestOutgoingForAnotherWorkIsRefused checks that a transition whose outgoing request
// names another work, or names no work, is refused as a contract error and writes nothing.
func TestOutgoingForAnotherWorkIsRefused(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	registerSample(t, store)

	cases := []struct {
		name string
		out  []work.Outgoing
	}{
		{"other", []work.Outgoing{{Kind: work.OutgoingExecute, WorkID: "work-2", ExecutionRequestID: "ex-9", ItemID: "i1", Generation: 3, ParticipantID: "p1"}}},
		{"unnamed", []work.Outgoing{{Kind: work.OutgoingExecute, ExecutionRequestID: "ex-8", ItemID: "i1", Generation: 3, ParticipantID: "p1"}}},
	}
	for _, c := range cases {
		_, _, err := store.Apply(ctx, workID, "cmd-"+c.name, "fp-"+c.name, fixedTransition(sampleState(), nil, c.out))
		if err == nil {
			t.Fatalf("%s: an outgoing request of another work was accepted", c.name)
		}
		if _, refusal := workstate.RefusalCode(err); refusal {
			t.Fatalf("%s: outgoing mismatch was a domain refusal (%v); it must be a contract error", c.name, err)
		}
	}
	pending, err := store.Pending(ctx, 10)
	if err != nil || len(pending) != len(sampleOutgoing()) {
		t.Fatalf("pending = %d, err %v; want the registration requests only", len(pending), err)
	}
	for _, p := range pending {
		if p.Outgoing.WorkID != workID || p.WorkID != workID {
			t.Fatalf("pending request %d has work %q, want %q", p.ID, p.Outgoing.WorkID, workID)
		}
	}
	closeStore(t, store)
}
