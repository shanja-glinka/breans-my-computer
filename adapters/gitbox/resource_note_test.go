package gitbox_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worknote"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const noteUUID = "0190cccc-bbbb-7ccc-8ddd-eeeeeeeeeeee"

// TestAFinishedWorkWhoseCopyIsReleasedBeforeTheFirstPassHasItsNoteWithTheLastResult checks D-141 with D-143: the release writes the note while the
// copy is there, so a work that ended and was released before any pass of the writer still has it, with the last result of the representative; and
// a pass after the release writes into the common git directory of the repository, with the branch of the record, and touches no copy.
func TestAFinishedWorkWhoseCopyIsReleasedBeforeTheFirstPassHasItsNoteWithTheLastResult(t *testing.T) {
	ctx := t.Context()
	s := newScenFor(t, noteUUID, done("i1"))
	notes := worknote.New(s.g, fixedClock{}.Now)
	writer := workruntime.NewWorkNoteWriter(s.store, notes, s.g, workruntime.FolderPolicy{UID: os.Getuid()}, fixedClock{}).WithBoxes(s.g)
	s.uc.WithFinalNote(writer)
	if err := s.uc.EnsureRecorded(ctx, noteUUID); err != nil {
		t.Fatal(err)
	}
	s.edit(t, noteUUID, func(st *work.State) {
		st.Attempts = append(st.Attempts, work.Attempt{
			ID: "a1", ItemID: "i1", ExecutionRequestID: "e1", ParticipantID: "p1", Outcome: work.OutcomeSubmitted,
			Result: &work.Result{ItemID: "i1", AttemptID: "a1", SubmittedBy: "p1", Text: "the final result of the work"},
		})
	})
	id, _ := s.g.Identify(ctx, s.box)
	notePath := filepath.Join(id.CommonDir, "breans", worknote.FileName(noteUUID))
	if _, err := os.Stat(notePath); !os.IsNotExist(err) {
		t.Fatalf("no note before the release: %v", err)
	}
	word, err := s.uc.Release(ctx, workruntime.ReleaseRequest{WorkID: noteUUID, Origin: threadcore.OriginHuman})
	if err != nil || word != "" {
		t.Fatalf("release: %q %v", word, err)
	}
	if _, err := os.Stat(s.box); !os.IsNotExist(err) {
		t.Fatalf("the copy is gone: %v", err)
	}
	raw, err := os.ReadFile(notePath)
	if err != nil || !strings.Contains(string(raw), "the final result of the work") {
		t.Fatalf("the note written at the release: %v\n%s", err, raw)
	}
	h, _, err := work.ParseNote(string(raw))
	if err != nil || h.Ref != "refs/heads/box/x" || h.Commit == "" {
		t.Fatalf("the header names the branch of the record: %+v %v", h, err)
	}
	// After the release the journal moves; the pass of the writer reaches the note through the common directory of the repository.
	s.edit(t, noteUUID, func(st *work.State) {
		st.Messages = append(st.Messages, work.Message{ID: "m1", AuthorID: "owner", Text: "a word of the owner after the release", Seq: 40})
	})
	if n, err := writer.Execute(ctx, true); err != nil || n != 1 {
		t.Fatalf("the pass after the release: %d %v", n, err)
	}
	raw, err = os.ReadFile(notePath)
	if err != nil || !strings.Contains(string(raw), "a word of the owner after the release") {
		t.Fatalf("the note after the release: %v\n%s", err, raw)
	}
	if _, err := os.Stat(s.box); !os.IsNotExist(err) {
		t.Fatal("the pass touches no directory of the copy")
	}
	// A record that does not name the repository on the disk writes nothing.
	s.edit(t, noteUUID, func(st *work.State) {
		st.Resource.Facts.RepoIno++
		st.Messages = append(st.Messages, work.Message{ID: "m2", AuthorID: "owner", Text: "another word", Seq: 41})
	})
	if n, err := writer.Execute(ctx, true); err != nil || n != 0 {
		t.Fatalf("an unproven repository: %d %v", n, err)
	}
	if got, _ := s.store.NoteStatus(ctx, noteUUID); got.Error != workruntime.NoteFailFolder {
		t.Fatalf("status: %+v", got)
	}
}
