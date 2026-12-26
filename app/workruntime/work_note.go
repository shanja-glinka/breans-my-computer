package workruntime

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// NoteWriteInterval is the least time between two writings of the note of one work (IMPL-071 Z7, r2 A.3); a stop of the core writes at once.
const NoteWriteInterval = 60 * time.Second

// Reasons the writing of a note fails, as the owner sees them in the folder of the work: words of the platform, never a path.
const (
	// NoteFailFolder: the folder of the work no longer passes the check of a folder, so nothing is written there.
	NoteFailFolder = "folder_not_valid"
	// NoteFailWrite: the directory of the notes could not be made or the file written (a link in the way, a full disk, a missing right).
	NoteFailWrite = "note_write_failed"
)

// NoteFiles is the place the notes are written to: the directory of the notes of a folder, outside git. adapters/worknote implements it.
type NoteFiles interface {
	// Write puts the text of the note of the work into the directory of the notes of the folder.
	Write(ctx context.Context, folder, workID, text string) error
	// WriteCommon puts the text into the directory of the notes of a common git directory the caller has proven to be the repository of the work:
	// the way of a work whose copy is gone, which touches no directory of the copy.
	WriteCommon(ctx context.Context, commonDir, workID, text string) error
}

// WorkNoteStore is what the writer of notes needs of the local store: the works, their state and folders, and the status of their notes.
type WorkNoteStore interface {
	workstate.Store
	workstate.Catalog
	workstate.NoteStatusStore
	FolderStore
}

// WorkNoteWriter writes the note of every work that has a folder (IMPL-071 Z7). A work whose journal moved since its last note is dirty; a
// pass writes the dirty works, none more often than NoteWriteInterval unless it is the pass of the stop. A failure does not stop the work and
// is recorded in its state for the owner; the next pass tries again.
type WorkNoteWriter struct {
	store  WorkNoteStore
	files  NoteFiles
	git    workstate.RepoGit
	policy FolderPolicy
	clock  ports.Clock
	boxes  workstate.BoxDisk
	mu     sync.Mutex
	tried  map[string]time.Time
}

// NewWorkNoteWriter wires the writer to the store, to the place of the notes, to the read side of git (nil: no branch is named) and to the policy
// of the check of a folder.
func NewWorkNoteWriter(store WorkNoteStore, files NoteFiles, git workstate.RepoGit, policy FolderPolicy, clock ports.Clock) *WorkNoteWriter {
	return &WorkNoteWriter{store: store, files: files, git: git, policy: policy, clock: clock, tried: map[string]time.Time{}}
}

// WithBoxes gives the writer the disk side of the resources: the proof that the common git directory of a released copy is the repository of
// the resource, which the note of a work without a copy is written to. Without it such a note is not written. It returns uc.
func (uc *WorkNoteWriter) WithBoxes(disk workstate.BoxDisk) *WorkNoteWriter {
	uc.boxes = disk
	return uc
}

// Flush writes the note of one work now, whatever the interval: the release of its copy calls it before the copy is taken away, so the note holds the
// last results. A failure of the writing is recorded in the status of the work and is not returned: it never stops a release. It returns an error only
// for a failure of the store.
func (uc *WorkNoteWriter) Flush(ctx context.Context, workID string) error {
	if uc.clock == nil {
		return errors.New("workruntime: the writer of notes needs a clock")
	}
	_, err := uc.one(ctx, workID, true)
	return err
}

// Execute runs one pass. final is true on the stop of the core: the interval is not kept. It returns the number of notes written and the
// first failure of the store itself (a failure of one note is recorded in its status and does not end the pass).
func (uc *WorkNoteWriter) Execute(ctx context.Context, final bool) (int, error) {
	if uc.clock == nil {
		return 0, errors.New("workruntime: the writer of notes needs a clock")
	}
	ids, err := uc.store.Works(ctx)
	if err != nil {
		return 0, fmt.Errorf("list works: %w", err)
	}
	written := 0
	for _, id := range ids {
		ok, err := uc.one(ctx, id, final)
		if err != nil {
			return written, err
		}
		if ok {
			written++
		}
	}
	return written, nil
}

// one writes the note of one work when it is dirty and its interval allows.
func (uc *WorkNoteWriter) one(ctx context.Context, workID string, final bool) (bool, error) {
	if !work.ValidNoteID(workID) {
		// The file of a note is named by the id of its work and read back by that name only: a work of another form of id has no note.
		return false, nil
	}
	path, mode, found, err := uc.store.Folder(ctx, workID)
	if err != nil {
		return false, err
	}
	if !found || mode == workbridgev1.WorkspaceNone || path == "" {
		return false, nil
	}
	st, err := uc.store.Load(ctx, workID)
	if err != nil {
		return false, fmt.Errorf("load work %q: %w", workID, err)
	}
	status, err := uc.store.NoteStatus(ctx, workID)
	if err != nil {
		return false, err
	}
	last := st.NextSeq - 1
	if last <= status.WrittenSeq && status.WrittenAtMs > 0 && status.Error == "" {
		return false, nil
	}
	now := uc.clock.Now()
	uc.mu.Lock()
	prev, tried := uc.tried[workID]
	if !final && tried && now.Sub(prev) < NoteWriteInterval {
		uc.mu.Unlock()
		return false, nil
	}
	uc.tried[workID] = now
	uc.mu.Unlock()
	text, _, _, folder, err := uc.compose(ctx, st, now)
	if err != nil {
		if errors.Is(err, errNoteFolder) {
			return false, uc.fail(ctx, workID, NoteFailFolder, now)
		}
		return false, err
	}
	if st.Resource != nil && st.Resource.State == work.ResourceReleased {
		err = uc.files.WriteCommon(ctx, commonDirOf(st.Resource.Facts.GitDir), workID, text)
	} else {
		err = uc.files.Write(ctx, folder, workID, text)
	}
	if err != nil {
		return false, uc.fail(ctx, workID, NoteFailWrite, now)
	}
	return true, uc.store.RecordNote(ctx, workID, last, now.UnixMilli())
}

var errNoteFolder = errors.New("unconfirmed work note folder")

// Compose returns the note and its confirmed branch without writing a file.
func (uc *WorkNoteWriter) Compose(ctx context.Context, workID string) (text, ref, commit string, err error) {
	st, err := uc.store.Load(ctx, workID)
	if err != nil {
		return "", "", "", err
	}
	text, ref, commit, _, err = uc.compose(ctx, st, uc.clock.Now())
	return text, ref, commit, err
}

// compose checks the repository and takes the result sequence from the local journal.
func (uc *WorkNoteWriter) compose(ctx context.Context, st work.State, now time.Time) (text, ref, commit, folder string, err error) {
	workID := st.Work.ID
	if st.Resource != nil && st.Resource.State == work.ResourceReleased {
		f := st.Resource.Facts
		if uc.boxes == nil || f.GitDir == "" || f.Branch == "" {
			return "", "", "", "", errNoteFolder
		}
		common := commonDirOf(f.GitDir)
		if dev, ino, err := uc.boxes.RepoIdentity(ctx, common); err != nil || dev != f.RepoDev || ino != f.RepoIno {
			return "", "", "", "", errNoteFolder
		}
		ref, commit = "refs/heads/"+f.Branch, ""
		if len(ref) > 200 {
			ref = ""
		}
		if ref != "" && uc.git != nil {
			if c, ok, err := uc.git.ResolveRef(ctx, common, ref); err == nil && ok && work.ValidNoteCommit(c) {
				commit = c
			}
		}
		if ref != "" && commit == "" && work.ValidNoteCommit(f.BaseCommit) {
			commit = f.BaseCommit
		}
		if commit == "" {
			ref = ""
		}

	} else {
		path, mode, found, e := uc.store.Folder(ctx, workID)
		if e != nil {
			return "", "", "", "", e
		}
		if !found || mode == workbridgev1.WorkspaceNone || path == "" {
			return "", "", "", "", errNoteFolder
		}
		others, e := uc.store.OtherFolders(ctx, workID)
		if e != nil {
			return "", "", "", "", e
		}
		folder, e = CheckFolder(path, uc.policy, others)
		if e != nil {
			return "", "", "", "", errNoteFolder
		}
		if uc.git != nil {
			// A folder that git cannot read is a folder without a branch; the note is still written.
			if r, c, err := uc.git.Head(ctx, folder); err == nil && work.ValidNoteCommit(c) && len(r) <= 200 {
				ref, commit = r, c
				if r == "" {
					commit = ""
				}
			}
		}

	}
	var first int64
	if journal, ok := uc.store.(interface {
		FirstResultSeq(context.Context, string) (int64, error)
	}); ok {
		first, err = journal.FirstResultSeq(ctx, workID)
		if err != nil {
			return "", "", "", "", err
		}
	}
	text = work.ComposeNote(work.NoteInput{State: st, UpdatedAtMs: now.UnixMilli(), Ref: ref, Commit: commit, FirstResultSeq: first})
	return text, ref, commit, folder, nil
}

// fail records the failure of the note of a work; it returns the error of the record, not the failure.
func (uc *WorkNoteWriter) fail(ctx context.Context, workID, reason string, now time.Time) error {
	return uc.store.RecordNoteFailure(ctx, workID, reason, now.UnixMilli())
}
