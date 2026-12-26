package workruntime

import (
	"context"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// continuationCommandPrefix starts the id of the local command that attaches the note of an earlier work, so attaching it twice is one command.
const continuationCommandPrefix = "continuation:"

// continuationNote is the note of an earlier work as a creation read it, with the branch it names when git confirms it.
type continuationNote struct {
	sourceID, title, text, ref, commit string
}

// WithContinuations lets the scenario build a work that continues the note of an earlier one (IMPL-071 Z7): book reads the note in the folder
// the owner chose for the new work, folders names that folder and clock stamps the attaching. Without it an attempt that carries a continuation
// is failed as continuation_note_unavailable; a computer without the capability is never handed one. It returns the receiver.
func (uc *ProcessCreation) WithContinuations(book workstate.NoteBook, folders FolderReader, clock ports.Clock) *ProcessCreation {
	uc.book, uc.noteFolders, uc.noteClock = book, folders, clock
	return uc
}

// readContinuation reads the note the creation asks to continue. The result is nil for a creation that continues nothing. A note that cannot be
// read, fails the checks of reading, or lies in no folder of this work is the failure code of the creation, and nothing is built.
func (uc *ProcessCreation) readContinuation(ctx context.Context, c ports.WorkCreation) (*continuationNote, string, error) {
	if c.ContinueFromWorkID == "" {
		return nil, "", nil
	}
	if uc.book == nil || uc.noteFolders == nil || !work.ValidNoteID(c.ContinueFromWorkID) || c.ContinueFromWorkID == c.WorkID {
		return nil, workbridgev1.CreationFailContinuation, nil
	}
	path, mode, found, err := uc.noteFolders.Folder(ctx, c.WorkID)
	if err != nil {
		return nil, "", fmt.Errorf("read the folder of work %q: %w", c.WorkID, err)
	}
	if !found || path == "" || mode == workbridgev1.WorkspaceNone {
		return nil, workbridgev1.CreationFailContinuation, nil
	}
	cand, text, err := uc.book.Read(ctx, path, c.ContinueFromWorkID)
	if err != nil || cand.ID != c.ContinueFromWorkID || text == "" {
		return nil, workbridgev1.CreationFailContinuation, nil
	}
	n := &continuationNote{sourceID: cand.ID, title: cand.Title, text: text}
	if cand.BranchState == workstate.NoteBranchOK {
		n.ref, n.commit = cand.Ref, cand.Tip
	}
	return n, "", nil
}

// attachContinuation attaches the note to the local work of the creation, once: the command id is the work's, so a redelivery replays it. It then
// records in the folder that this work continued the note; a failure of that hint is not a failure of the work.
func (uc *ProcessCreation) attachContinuation(ctx context.Context, c ports.WorkCreation, n *continuationNote) error {
	if n == nil {
		return nil
	}
	if uc.noteClock == nil {
		return errors.New("workruntime: a continuation needs a clock")
	}
	in := work.AttachContinuationInput{
		CommandRef: continuationCommandPrefix + c.WorkID, Origin: threadcore.OriginSystem, NowMs: nowMs(uc.noteClock),
		SourceWorkID: n.sourceID, SourceTitle: n.title, BranchRef: n.ref, BaseCommit: n.commit, Text: n.text,
	}
	fingerprint := continuationCommandPrefix + n.sourceID + ":" + work.NoteDigestOf(n.text)
	if _, _, err := uc.states.Apply(ctx, c.WorkID, in.CommandRef, fingerprint, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.AttachContinuation(in)
	}); err != nil {
		return fmt.Errorf("attach the continuation to work %q: %w", c.WorkID, err)
	}
	if path, _, found, err := uc.noteFolders.Folder(ctx, c.WorkID); err == nil && found && path != "" {
		_ = uc.book.RecordContinuation(ctx, path, n.sourceID, c.WorkID)
	}
	return nil
}

// projectSourceMemo pins the source to the same creation attempt as the registration.
type projectSourceMemo interface {
	SetProjectSource(context.Context, string, int64, string) error
	ProjectSource(context.Context, string, int64) (string, error)
}

// WithProjectNotes lets the registration attach a note after Core can confirm both audiences.
func (r *CreationRegistrar) WithProjectNotes(proc *ProcessCreation) *CreationRegistrar {
	r.projects = proc
	return r
}

func (uc *ProcessCreation) rememberProject(ctx context.Context, c ports.WorkCreation, source string) error {
	if memo, ok := uc.memoW.(projectSourceMemo); ok {
		return memo.SetProjectSource(ctx, c.WorkID, c.Attempt, source)
	}
	return nil
}

// attachProject recovers the source after a restart without composing a second version of an attached note.
func (uc *ProcessCreation) attachProject(ctx context.Context, w work.Work, attempt int64) error {
	memo, ok := uc.memoR.(projectSourceMemo)
	if !ok {
		return nil
	}
	source, err := memo.ProjectSource(ctx, w.ID, attempt)
	if err != nil || source == "" {
		return err
	}
	st, err := uc.states.Load(ctx, w.ID)
	if err != nil || st.Continuation != nil || st.Work.OwnerID != w.OwnerID {
		return err
	}
	note, err := uc.create.projects.previousNote(ctx, w.ID, w.OwnerID, source)
	if err != nil {
		return err
	}
	return uc.attachContinuation(ctx, ports.WorkCreation{WorkID: w.ID}, note)
}
