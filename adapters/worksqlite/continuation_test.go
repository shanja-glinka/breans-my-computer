package worksqlite_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const noteSource = "0190bbbb-bbbb-7ccc-8ddd-eeeeeeeeeeee"

// TestContinuationSurvivesAReloadAndIsWrittenOnce: the continuation attached by the command is stored in its own table with its text, read back
// whole, its event enters the journal, and the status of the note of the work is recorded and cleared.
func TestContinuationSurvivesAReloadAndIsWrittenOnce(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	text := "# note\nthe earlier work\n"
	in := work.AttachContinuationInput{
		CommandRef: "cont-1", Origin: "system", NowMs: 7_000, SourceWorkID: noteSource, SourceTitle: "earlier",
		BranchRef: "refs/heads/box/p-12345678", BaseCommit: "0123456789abcdef0123456789abcdef01234567", Text: text,
	}
	rec, state, err := store.Apply(ctx, workID, "cont-1", "fp-c", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.AttachContinuation(in)
	})
	if err != nil || !rec.Applied || rec.LastSeq == 0 {
		t.Fatalf("attach: %+v %v", rec, err)
	}
	if state.Continuation == nil || state.Continuation.Text != text {
		t.Fatalf("state = %+v", state.Continuation)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded.Continuation, state.Continuation) {
		t.Fatalf("loaded %+v, want %+v", loaded.Continuation, state.Continuation)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM events WHERE kind = 'continuation_attached'"); n != 1 {
		t.Fatalf("%d continuation events in the journal", n)
	}
	// The status of the note: nothing before, a failure, then a good writing that clears it.
	if st, err := store.NoteStatus(ctx, workID); err != nil || st.WrittenAtMs != 0 || st.Error != "" {
		t.Fatalf("fresh status %+v %v", st, err)
	}
	if err := store.RecordNoteFailure(ctx, workID, "note_write_failed", 8_000); err != nil {
		t.Fatal(err)
	}
	if st, _ := store.NoteStatus(ctx, workID); st.Error != "note_write_failed" || st.ErrorAtMs != 8_000 {
		t.Fatalf("failure status %+v", st)
	}
	if err := store.RecordNote(ctx, workID, 12, 9_000); err != nil {
		t.Fatal(err)
	}
	if st, _ := store.NoteStatus(ctx, workID); st.Error != "" || st.WrittenSeq != 12 || st.WrittenAtMs != 9_000 {
		t.Fatalf("written status %+v", st)
	}
}
