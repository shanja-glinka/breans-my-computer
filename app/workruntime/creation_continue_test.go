package workruntime

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

const earlierWork = "0190bbbb-bbbb-7ccc-8ddd-eeeeeeeeeeee"

// fakeBook is the notes of the folders: what Read returns for each folder, and the continuations recorded.
type fakeBook struct {
	cand     workstate.NoteCandidate
	text     string
	err      error
	recorded [][2]string
}

func (b *fakeBook) Candidates(context.Context, string, string) ([]workstate.NoteCandidate, error) {
	return []workstate.NoteCandidate{b.cand}, nil
}

func (b *fakeBook) Read(context.Context, string, string) (workstate.NoteCandidate, string, error) {
	return b.cand, b.text, b.err
}

func (b *fakeBook) RecordContinuation(_ context.Context, _, from, to string) error {
	b.recorded = append(b.recorded, [2]string{from, to})
	return nil
}

type fixedClock struct{}

func (fixedClock) Now() time.Time { return time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC) }

// continuingRig is a computer whose folder holds the note of an earlier work.
func continuingRig(t *testing.T, book *fakeBook) *creationRig {
	t.Helper()
	c := newCreationRig(t, developmentAssembly())
	if err := c.folders.SetFolder(context.Background(), testWorkID, filepath.Join(c.fr.home, "proj"), workbridgev1.WorkspaceWrite); err != nil {
		t.Fatal(err)
	}
	c.proc.WithContinuations(book, c.folders, fixedClock{})
	return c
}

func continuing(n int64) ports.WorkCreation {
	cr := creationAttempt(n)
	cr.ContinueFromWorkID = earlierWork
	return cr
}

// TestCreationAttachesTheNoteOfTheEarlierWorkOnce: a creation that continues a note builds the work, attaches the note with the branch git confirmed,
// records the continuation in the folder, and a redelivery attaches nothing twice.
func TestCreationAttachesTheNoteOfTheEarlierWorkOnce(t *testing.T) {
	book := &fakeBook{text: "# note\nfirst\n", cand: workstate.NoteCandidate{ID: earlierWork, Title: "earlier", Ref: "refs/heads/box/p-1", Commit: "0123456789abcdef0123456789abcdef01234567", BranchState: workstate.NoteBranchOK, Tip: "89abcdef0123456789abcdef0123456789abcdef"}}
	c := continuingRig(t, book)
	if res := c.run(t, continuing(1)); res.Outcome != CreationBuilt {
		t.Fatalf("outcome = %v", res.Outcome)
	}
	k := c.st.states[testWorkID].Continuation
	if k == nil || k.SourceWorkID != earlierWork || k.Text != book.text || k.BranchRef != "refs/heads/box/p-1" || k.BaseCommit != "89abcdef0123456789abcdef0123456789abcdef" {
		t.Fatalf("continuation = %+v", k)
	}
	if len(book.recorded) != 1 || book.recorded[0] != [2]string{earlierWork, testWorkID} {
		t.Fatalf("recorded = %v", book.recorded)
	}
	seq := c.st.states[testWorkID].NextSeq
	if res := c.run(t, continuing(1)); res.Outcome != CreationSkipped || c.st.states[testWorkID].NextSeq != seq {
		t.Fatalf("a redelivery changed the work: %v", res.Outcome)
	}
}

// TestCreationWithABranchThatGitDoesNotConfirmKeepsNoBranch: the note is attached with no branch when its branch is missing.
func TestCreationWithABranchThatGitDoesNotConfirmKeepsNoBranch(t *testing.T) {
	book := &fakeBook{text: "note", cand: workstate.NoteCandidate{ID: earlierWork, Title: "earlier", Ref: "refs/heads/gone", Commit: "0123456789abcdef0123456789abcdef01234567", BranchState: workstate.NoteBranchMissing}}
	c := continuingRig(t, book)
	c.run(t, continuing(1))
	if k := c.st.states[testWorkID].Continuation; k == nil || k.BranchRef != "" || k.BaseCommit != "" {
		t.Fatalf("continuation = %+v", k)
	}
}

// TestCreationThatCannotReadTheNoteBuildsNothing: an unreadable note, or a computer without notes, fails the creation with the code of the
// continuation and builds no work.
func TestCreationThatCannotReadTheNoteBuildsNothing(t *testing.T) {
	for name, setup := range map[string]func(*creationRig, *fakeBook){
		"unreadable": func(_ *creationRig, b *fakeBook) { b.err = errors.New("refused") },
		"other id":   func(_ *creationRig, b *fakeBook) { b.cand.ID = "0190bbbb-bbbb-7ccc-8ddd-eeeeeeeeeee0"; b.text = "x" },
		"no book":    func(c *creationRig, _ *fakeBook) { c.proc.book = nil },
	} {
		book := &fakeBook{text: "x", cand: workstate.NoteCandidate{ID: earlierWork, Title: "t"}}
		c := continuingRig(t, book)
		setup(c, book)
		res := c.run(t, continuing(1))
		if res.Outcome != CreationFailed || res.Code != workbridgev1.CreationFailContinuation || len(c.st.states) != 0 {
			t.Errorf("%s: outcome %v code %q states %d", name, res.Outcome, res.Code, len(c.st.states))
		}
	}
}
