package workruntime

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// noteRig is the store of the writer of notes over the memory store of the tests: the works of the store, the folders and the statuses.
type noteRig struct {
	*memStore
	*memFolders
	mu     sync.Mutex
	status map[string]workstate.NoteStatus
}

func (n *noteRig) Works(context.Context) ([]string, error) {
	var ids []string
	for id := range n.states {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}

func (n *noteRig) RecordNote(_ context.Context, id string, seq, at int64) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.status[id] = workstate.NoteStatus{WrittenSeq: seq, WrittenAtMs: at}
	return nil
}

func (n *noteRig) RecordNoteFailure(_ context.Context, id, reason string, at int64) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	st := n.status[id]
	st.Error, st.ErrorAtMs = reason, at
	n.status[id] = st
	return nil
}

func (n *noteRig) NoteStatus(_ context.Context, id string) (workstate.NoteStatus, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.status[id], nil
}

// recordingFiles keeps what the writer wrote, or fails.
type recordingFiles struct {
	fail  error
	wrote map[string]string
	where map[string]string
}

func (f *recordingFiles) Write(_ context.Context, folder, id, text string) error {
	if f.fail != nil {
		return f.fail
	}
	f.wrote[id], f.where[id] = text, folder
	return nil
}

func (f *recordingFiles) WriteCommon(ctx context.Context, commonDir, id, text string) error {
	return f.Write(ctx, commonDir, id, text)
}

type noteClock struct{ now time.Time }

func (c *noteClock) Now() time.Time { return c.now }

type headGit struct{ workstate.RepoGit }

func (headGit) Head(context.Context, string) (ref, commit string, err error) {
	return "refs/heads/box/p-12345678", "0123456789abcdef0123456789abcdef01234567", nil
}

// TestWorkNoteWriterWritesDirtyWorksOnTheIntervalAndAtTheStop: a work with a folder gets its note with the branch of its folder; a second pass at
// once writes nothing; after the journal moved the interval is kept, and the pass of the stop writes at once.
func TestWorkNoteWriterWritesDirtyWorksOnTheIntervalAndAtTheStop(t *testing.T) {
	ctx := context.Background()
	c := newCreationRig(t, developmentAssembly())
	proj := filepath.Join(c.fr.home, "proj")
	if err := c.folders.SetFolder(ctx, testWorkID, proj, workbridgev1.WorkspaceWrite); err != nil {
		t.Fatal(err)
	}
	c.run(t, creationAttempt(1))
	asUUID(c)
	rig := &noteRig{memStore: c.st, memFolders: c.folders, status: map[string]workstate.NoteStatus{}}
	files := &recordingFiles{wrote: map[string]string{}, where: map[string]string{}}
	clock := &noteClock{now: time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)}
	w := NewWorkNoteWriter(rig, files, headGit{}, c.fr.policy, clock)
	if n, err := w.Execute(ctx, false); err != nil || n != 1 {
		t.Fatalf("first pass wrote %d: %v", n, err)
	}
	h, _, err := work.ParseNote(files.wrote[noteWorkUUID])
	if err != nil || h.ID != noteWorkUUID && !strings.Contains(files.wrote[noteWorkUUID], noteWorkUUID) || h.Ref != "refs/heads/box/p-12345678" {
		t.Fatalf("note header %+v err %v", h, err)
	}
	if files.where[noteWorkUUID] != proj {
		t.Fatalf("written for folder %q, want %q", files.where[noteWorkUUID], proj)
	}
	if n, _ := w.Execute(ctx, false); n != 0 {
		t.Fatalf("an unchanged work wrote %d notes", n)
	}
	// The journal moves: the interval holds the write back, the stop does not.
	st := c.st.states[noteWorkUUID]
	moved, _, _, err := st.AttachContinuation(work.AttachContinuationInput{CommandRef: "c", Origin: "system", NowMs: 5, SourceWorkID: earlierWork, SourceTitle: "t", Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	c.st.states[noteWorkUUID] = moved
	clock.now = clock.now.Add(10 * time.Second)
	if n, _ := w.Execute(ctx, false); n != 0 {
		t.Fatalf("a pass inside the interval wrote %d", n)
	}
	if n, _ := w.Execute(ctx, true); n != 1 {
		t.Fatalf("the pass of the stop wrote %d", n)
	}
}

// TestWorkNoteWriterRecordsAFailureForTheOwnerAndTriesAgain: a failure of the writing or a folder that no longer passes the check is recorded in the
// state of the work as a word of the platform, never a path, stops nothing, and the next pass writes the note.
func TestWorkNoteWriterRecordsAFailureForTheOwnerAndTriesAgain(t *testing.T) {
	ctx := context.Background()
	c := newCreationRig(t, developmentAssembly())
	proj := filepath.Join(c.fr.home, "proj")
	if err := c.folders.SetFolder(ctx, testWorkID, proj, workbridgev1.WorkspaceWrite); err != nil {
		t.Fatal(err)
	}
	c.run(t, creationAttempt(1))
	asUUID(c)
	rig := &noteRig{memStore: c.st, memFolders: c.folders, status: map[string]workstate.NoteStatus{}}
	files := &recordingFiles{fail: errors.New("disk full at " + proj), wrote: map[string]string{}, where: map[string]string{}}
	w := NewWorkNoteWriter(rig, files, nil, c.fr.policy, &noteClock{now: time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)})
	if n, err := w.Execute(ctx, true); err != nil || n != 0 {
		t.Fatalf("a failed write: %d %v", n, err)
	}
	if st := rig.status[noteWorkUUID]; st.Error != NoteFailWrite || strings.Contains(st.Error, proj) {
		t.Fatalf("status = %+v", st)
	}
	files.fail = nil
	if n, _ := w.Execute(ctx, true); n != 1 || rig.status[noteWorkUUID].Error != "" {
		t.Fatalf("the retry wrote %d, status %+v", n, rig.status[noteWorkUUID])
	}
	// A folder that fails the check (the home directory itself) is not written to.
	c.folders.paths[noteWorkUUID] = c.fr.home
	c.st.states[noteWorkUUID] = func() work.State { s := c.st.states[noteWorkUUID]; s.NextSeq += 3; return s }()
	if n, _ := w.Execute(ctx, true); n != 0 || rig.status[noteWorkUUID].Error != NoteFailFolder {
		t.Fatalf("a folder that fails the check: wrote %d, status %+v", n, rig.status[noteWorkUUID])
	}
}

// noteWorkUUID is the id the work of these tests takes when asUUID renames it: the id of a work Core made.
const noteWorkUUID = "0190cccc-bbbb-7ccc-8ddd-eeeeeeeeeeee"

// asUUID gives the built work and its folder the id of a work Core made; the note of a work of another form of id is not written.
func asUUID(c *creationRig) {
	st := c.st.states[testWorkID]
	st.Work.ID = noteWorkUUID
	c.st.states[noteWorkUUID] = st
	delete(c.st.states, testWorkID)
	c.folders.paths[noteWorkUUID], c.folders.modes[noteWorkUUID] = c.folders.paths[testWorkID], c.folders.modes[testWorkID]
	delete(c.folders.paths, testWorkID)
	delete(c.folders.modes, testWorkID)
}

// TestWorkNoteWriterSkipsAWorkWhoseIdIsNotAUUID: no note is written, and nothing is recorded, for a work that has no id of the form of the name of a note.
func TestWorkNoteWriterSkipsAWorkWhoseIdIsNotAUUID(t *testing.T) {
	ctx := context.Background()
	c := newCreationRig(t, developmentAssembly())
	if err := c.folders.SetFolder(ctx, testWorkID, filepath.Join(c.fr.home, "proj"), workbridgev1.WorkspaceWrite); err != nil {
		t.Fatal(err)
	}
	c.run(t, creationAttempt(1))
	rig := &noteRig{memStore: c.st, memFolders: c.folders, status: map[string]workstate.NoteStatus{}}
	files := &recordingFiles{wrote: map[string]string{}, where: map[string]string{}}
	if n, err := NewWorkNoteWriter(rig, files, nil, c.fr.policy, &noteClock{now: time.Now()}).Execute(ctx, true); err != nil || n != 0 || len(files.wrote) != 0 || len(rig.status) != 0 {
		t.Fatalf("wrote %d, %v, status %v", n, err, rig.status)
	}
}
