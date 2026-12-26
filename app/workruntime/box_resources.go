package workruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ErrFolderGate reports a folder that the resource of its work does not admit now: the copy is being taken away, is gone, is being made
// again or is blocked (D-143). It is the one answer of every way into the folder: a move, a prepared request, an attachment and a shell.
var ErrFolderGate = errors.New("the folder of the work is not available now")

// Words of the disk checks of a release and an open that the domain does not name.
const (
	// ReasonReleaseRefused is a release git refused: the copy changed under it, or holds a lock.
	ReasonReleaseRefused = "release_refused"
	// ReasonOpenFailed is an open git could not do.
	ReasonOpenFailed = "open_failed"
	// ReasonFolderMissing is a work that has no copy folder on this computer.
	ReasonFolderMissing = "no_copy"
	// ReasonProjectBoxUnmerged is a child whose commits are still outside the Work branch.
	ReasonProjectBoxUnmerged = "project_box_unmerged"
)

// maxUntrackedShown bounds the list of what a release would remove, shown to the owner before it.
const maxUntrackedShown = 20

// BoxResources owns the resource of a work, the copy of its project (IMPL-071, D-143): the record, the checks of the release, the
// execution of the release and of the open on the disk, their recovery, the gate of the folder and the reserve of the terminal. It is the one
// owner of the lock of a repository: every move of the resource and every grant of the folder to a shell runs under it.
type BoxResources struct {
	trials TrialDecisions
	book   workstate.ResourceBook
	notes  NoteFlusher
	disk   workstate.BoxDisk
	ids    ports.IDGenerator
	clock  ports.Clock
	log    *slog.Logger
	// preparation installs the dependencies of the copies (D-223); nil leaves them as git makes them.
	preparation ProjectPreparation

	mu    sync.Mutex
	locks map[[2]uint64]*sync.Mutex
	// unprepared is why the last turn of a work was let go without the dependencies of its copy; the start of the turn tells the participant.
	unprepared map[string]string
}

// NewBoxResources wires the scenario to the store, the disk, the identifier generator and the clock. The log may be nil.
func NewBoxResources(book workstate.ResourceBook, disk workstate.BoxDisk, ids ports.IDGenerator, clock ports.Clock, log *slog.Logger) *BoxResources {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &BoxResources{book: book, disk: disk, ids: ids, clock: clock, log: log, locks: map[[2]uint64]*sync.Mutex{}, unprepared: map[string]string{}}
}

// NoteFlusher writes the note of a work now. The writer of notes implements it.
type NoteFlusher interface {
	// Flush writes the note of the work at once; a failure of the writing is recorded in the state of the work, an error is a failure of the store.
	Flush(ctx context.Context, workID string) error
}

// WithFinalNote gives the release the writer of the note: before the copy is taken away the note is written with the last results, so a work whose
// copy is gone has its note (D-141, D-143). A failure to write never stops a release. It returns uc.
func (uc *BoxResources) WithFinalNote(n NoteFlusher) *BoxResources {
	uc.notes = n
	return uc
}

// lock takes the lock of the repository and returns its release.
func (uc *BoxResources) lock(dev, ino uint64) func() {
	uc.mu.Lock()
	k := [2]uint64{dev, ino}
	m := uc.locks[k]
	if m == nil {
		m = &sync.Mutex{}
		uc.locks[k] = m
	}
	uc.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// repoOf returns the identity of the repository the work's record names; zero when the work has no record.
func repoOf(st work.State) (dev, ino uint64) {
	if st.Resource == nil {
		return 0, 0
	}
	return st.Resource.Facts.RepoDev, st.Resource.Facts.RepoIno
}

// commonDirOf is the common git directory of a worktree whose administrative directory is gitDir: <common>/worktrees/<name>.
func commonDirOf(gitDir string) string { return filepath.Dir(filepath.Dir(gitDir)) }

// apply runs one transition of the resource as a command of its own.
func (uc *BoxResources) apply(ctx context.Context, workID, kind, key string, fn workstate.Transition) (work.State, error) {
	id, err := uc.ids.NewID()
	if err != nil {
		return work.State{}, fmt.Errorf("new command id: %w", err)
	}
	_, st, err := uc.book.Apply(ctx, workID, kind+"-"+id, kind+"|"+key, fn)
	return st, err
}

// state loads the work.
func (uc *BoxResources) state(ctx context.Context, workID string) (work.State, error) {
	return uc.book.Load(ctx, workID)
}

// Admit answers the gate of the folder: nil when the work has no resource or its resource admits the folder, ErrFolderGate otherwise.
// A work that is not registered has no gate.
func (uc *BoxResources) Admit(ctx context.Context, workID string) error {
	st, err := uc.state(ctx, workID)
	if errors.Is(err, workstate.ErrUnknownWork) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.Resource.AdmitsFolder() {
		return ErrFolderGate
	}
	return nil
}

// EnsureRecorded makes the record of the copy of a work that has one and no record yet: the folder of the work is a copy made by this
// program (it lies in the directory of the boxes and is a worktree on a branch of a box), and the record is made only when what the disk
// shows is consistent.
func (uc *BoxResources) EnsureRecorded(ctx context.Context, workID string) error {
	st, err := uc.state(ctx, workID)
	if errors.Is(err, workstate.ErrUnknownWork) || err != nil {
		if errors.Is(err, workstate.ErrUnknownWork) {
			return nil
		}
		return err
	}
	if st.Resource != nil {
		return nil
	}
	path, mode, found, err := uc.book.Folder(ctx, workID)
	if err != nil || !found || path == "" || mode == workbridgev1.WorkspaceNone || filepath.Base(filepath.Dir(path)) != BoxDirName {
		return err
	}
	id, err := uc.disk.Identify(ctx, path)
	if err != nil || !id.BackLinked || !strings.HasPrefix(id.Head, "refs/heads/"+BoxBranchPrefix) || id.GitDir == "" {
		return nil
	}
	branch := strings.TrimPrefix(id.Head, "refs/heads/")
	commit, err := uc.disk.Commit(ctx, id.CommonDir, branch)
	if err != nil {
		return nil
	}
	facts := work.BoxFacts{Path: path, GitDir: id.GitDir, Branch: branch, BaseCommit: commit, RepoDev: id.RepoDev, RepoIno: id.RepoIno, DirDev: id.DirDev, DirIno: id.DirIno}
	unlock := uc.lock(id.RepoDev, id.RepoIno)
	defer unlock()
	_, err = uc.apply(ctx, workID, "resource-record", workID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RecordResource(work.ResourceInput{CommandRef: workID, Origin: threadcore.OriginSystem, Facts: facts})
	})
	return err
}

// ReleaseRequest asks to take the copy of a work away. Auto marks a request of the cooperator or of the setting: it is allowed only for a copy
// that holds nothing but the clean tracked tree.
type ReleaseRequest struct {
	trial  bool
	WorkID string
	Origin threadcore.Origin
	Auto   bool
}

// verify compares the directory the disk shows with the record. It returns "" when they are the same, ErrBoxMissing as a word of its own
// and a block word otherwise.
func (uc *BoxResources) verify(ctx context.Context, f work.BoxFacts) (id workstate.BoxIdentity, word string) {
	id, err := uc.disk.Identify(ctx, f.Path)
	switch {
	case errors.Is(err, workstate.ErrBoxMissing):
		return id, "missing"
	case errors.Is(err, workstate.ErrBoxNotRepository):
		return id, work.BlockForeignDirectory
	case err != nil:
		return id, work.BlockIdentityUnknown
	}
	if id.DirDev != f.DirDev || id.DirIno != f.DirIno || id.RepoDev != f.RepoDev || id.RepoIno != f.RepoIno || !id.BackLinked || id.GitDir != f.GitDir {
		return id, work.BlockForeignDirectory
	}
	if id.Head != "refs/heads/"+f.Branch {
		// The copy is on another branch (or no branch): the admission refuses every move and the terminal until the owner returns to the branch
		// and checks the folder again, or binds it again (D-143).
		return id, work.BlockHeadChanged
	}
	return id, ""
}

// OpMark is what the administrative directory of a copy carries in breans-op for the operation opID of the work workID: the proof that the
// registration was made by an operation of this work and not by another work or by hand.
func OpMark(workID, opID string) string { return workID + "|" + opID }

// markIsOf reports whether the mark names an operation of the work.
func markIsOf(workID, mark string) bool {
	rest, ok := strings.CutPrefix(mark, workID+"|")
	return ok && rest != ""
}

// shellWord returns the reason the reserves of the terminal of the work stop a release, or "".
func (uc *BoxResources) shellWord(ctx context.Context, workID string) (string, error) {
	res, err := uc.book.ShellReserves(ctx, workID)
	if err != nil {
		return "", err
	}
	word := ""
	for _, r := range res {
		switch r.State {
		case workstate.ShellUnknown:
			return work.ReleaseTerminalUnknown, nil
		case workstate.ShellReserved, workstate.ShellLive, workstate.ShellRevoking:
			word = work.ReleaseTerminalOpen
		}
	}
	return word, nil
}

// neighbourWord returns ReleaseNeighbourWork when another work with an unfinished task is bound to a folder of the same repository.
func (uc *BoxResources) neighbourWord(ctx context.Context, workID string, dev, ino uint64) (string, error) {
	peers, err := uc.book.PeerFolders(ctx, workID)
	if err != nil {
		return "", err
	}
	for _, p := range peers {
		if !p.Active {
			continue
		}
		pd, pi := p.RepoDev, p.RepoIno
		if !p.HasIdentity {
			var err error
			if pd, pi, err = uc.disk.RepoIdentity(ctx, p.Path); err != nil {
				continue
			}
		}
		if pd == dev && pi == ino {
			return work.ReleaseNeighbourWork, nil
		}
	}
	return "", nil
}

// Release takes the copy of the work away when every condition of D-143 holds. It returns the word of the refusal, or "" when the copy is gone
// (released), and an error only for what could not be decided. The record of the intent is written before the disk is touched; the disk
// checks follow it, so no move starts between the checks and the removal, and a check that fails returns the resource to active with its reason.
func (uc *BoxResources) Release(ctx context.Context, req ReleaseRequest) (string, error) {
	if err := uc.EnsureRecorded(ctx, req.WorkID); err != nil {
		return "", err
	}
	st, err := uc.state(ctx, req.WorkID)
	if err != nil {
		return "", err
	}
	if st.Resource == nil {
		return work.ReleaseNotActive, nil
	}
	unlock := uc.lock(repoOf(st))
	defer unlock()
	if st, err = uc.state(ctx, req.WorkID); err != nil {
		return "", err
	}
	if st.Trial.Active() && !req.trial {
		return work.ReleaseBlocked, nil
	}
	if word := st.ReleaseRefusal(); word != "" {
		return word, nil
	}
	f := st.Resource.Facts
	if word, err := uc.shellWord(ctx, req.WorkID); err != nil || word != "" {
		return word, err
	}
	if word, err := uc.neighbourWord(ctx, req.WorkID, f.RepoDev, f.RepoIno); err != nil || word != "" {
		return word, err
	}
	if uc.notes != nil {
		// The last results go into the note while the copy is there; a refusal to write is recorded for the owner and does not hold the release.
		if err := uc.notes.Flush(ctx, req.WorkID); err != nil {
			uc.log.WarnContext(ctx, "note before a release not written", slog.String("work", req.WorkID), slog.Any("error", err))
		}
	}
	opID, err := uc.ids.NewID()
	if err != nil {
		return "", err
	}
	if st, err = uc.apply(ctx, req.WorkID, "resource-releasing", opID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.BeginRelease(work.ResourceInput{CommandRef: opID, Origin: req.Origin, OpID: opID})
	}); err != nil {
		if code := work.RefusalCode(err); code != "" {
			return code, nil
		}
		return "", err
	}
	dirty := ""
	if req.Auto {
		dirty = work.ReleaseDirtyIgnored
	}
	return uc.execRelease(ctx, req.WorkID, st, dirty)
}

// finish records the result of the open operation.
func (uc *BoxResources) finish(ctx context.Context, workID string, st work.State, done bool, reason string, facts work.BoxFacts) (work.State, error) {
	r := st.Resource
	return uc.apply(ctx, workID, "resource-finish", r.Last.ID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.FinishResource(work.ResourceInput{CommandRef: r.Last.ID + "-end", Origin: threadcore.OriginSystem, OpID: r.Last.ID, Generation: r.Generation, Done: done, Reason: reason, Facts: facts})
	})
}

// execRelease runs the disk side of a release the record names as pending. It is safe to run again: the branches follow D-143 (r3, r5). A
// release the cooperator asked for (its operation id starts with work.CoopOpPrefix) is judged by the rule of the cooperator whoever runs it: a copy
// that holds anything but the clean tracked tree is refused with needs_owner. dirty is the reason of a copy that holds untracked or ignored data when
// the release was asked for by the setting of the work ("" when the owner asked, who is shown the list first).
func (uc *BoxResources) execRelease(ctx context.Context, workID string, st work.State, dirty string) (string, error) {
	if strings.HasPrefix(st.Resource.Last.ID, work.CoopOpPrefix) {
		dirty = work.ReleaseNeedsOwner
	}
	r := st.Resource
	f := r.Facts
	stop := func(reason string) (string, error) {
		_, err := uc.finish(ctx, workID, st, false, reason, work.BoxFacts{})
		return reason, err
	}
	if uc.preparation != nil {
		// Nothing installs or runs in a copy that is looked at and taken away (D-223 item 5).
		if err := uc.preparation.Release(ctx, workID); err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return stop(ReasonReleaseRefused)
		}
	}
	id, word := uc.verify(ctx, f)
	common := commonDirOf(f.GitDir)
	switch word {
	case work.BlockHeadChanged:
		return stop(work.ReleaseOtherBranch)
	case "missing":
		reg, err := uc.disk.Registered(ctx, common, f.Path)
		if err != nil {
			return stop(work.BlockStaleRegistration)
		}
		if reg.Registered && (reg.Admin != f.GitDir || !markIsOf(workID, reg.Op)) {
			return stop(work.BlockStaleRegistration)
		}
		if has, err := uc.disk.HasBranch(ctx, common, f.Branch); err != nil || !has {
			return stop(work.ReleaseBranchMissing)
		}
		if word, err := uc.shellWord(ctx, workID); err != nil {
			return "", err
		} else if word != "" {
			return stop(word)
		}
		if word, err := uc.neighbourWord(ctx, workID, f.RepoDev, f.RepoIno); err != nil {
			return "", err
		} else if word != "" {
			return stop(word)
		}
		if reason := uc.releaseProjectBoxes(ctx, f, dirty); reason != "" {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return stop(reason)
		}
		if reg.Registered {
			// The directory is gone and git still lists it: the registration is dropped only when it is provably the one of this copy: the
			// recorded administrative directory AND the mark of an operation of this work. Without the mark nothing is removed (D-143).
			if err := uc.disk.DropRegistration(ctx, common, f.Path); err != nil {
				return stop(work.BlockStaleRegistration)
			}
		}
		return uc.released(ctx, workID, st)
	case "":
	default:
		return stop(word)
	}
	if id.Head != "refs/heads/"+f.Branch {
		return stop(work.ReleaseOtherBranch)
	}
	if has, err := uc.disk.HasBranch(ctx, common, f.Branch); err != nil || !has {
		return stop(work.ReleaseBranchMissing)
	}
	clean, err := uc.disk.TreeClean(ctx, f.Path)
	if st.Trial.Active() {
		dirty = work.ReleaseDirtyIgnored
		if err == nil && !clean {
			archive, ok := uc.disk.(interface {
				SaveTrialCopy(context.Context, workstate.ResultPlace) error
			})
			place, bound := resultPlace(st)
			if !ok || !bound || place.Copy == "" || archive.SaveTrialCopy(ctx, place) != nil {
				return stop(work.ReleaseTreeNotClean)
			}
			clean, err = uc.disk.TreeClean(ctx, f.Path)
		}
	}
	if err != nil || !clean {
		return stop(work.ReleaseTreeNotClean)
	}
	if dirty != "" {
		if _, total, err := uc.disk.Untracked(ctx, f.Path, 1); err != nil || total > 0 {
			return stop(dirty)
		}
	}
	if word, err := uc.shellWord(ctx, workID); err != nil {
		return "", err
	} else if word != "" {
		return stop(word)
	}
	if word, err := uc.neighbourWord(ctx, workID, f.RepoDev, f.RepoIno); err != nil {
		return "", err
	} else if word != "" {
		return stop(word)
	}
	if reason := uc.releaseProjectBoxes(ctx, f, dirty); reason != "" {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return stop(reason)
	}
	if err := uc.disk.Release(ctx, common, f.Path); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return stop(ReasonReleaseRefused)
	}
	return uc.released(ctx, workID, st)
}

func recordedProjectBox(f work.BoxFacts) workstate.ProjectBoxParent {
	return workstate.ProjectBoxParent{
		Path: f.Path, GitDir: f.GitDir, Branch: f.Branch,
		DirDev: f.DirDev, DirIno: f.DirIno, RepoDev: f.RepoDev, RepoIno: f.RepoIno,
	}
}

func (uc *BoxResources) releaseProjectBoxes(ctx context.Context, f work.BoxFacts, dirty string) string {
	lifecycle, ok := uc.disk.(workstate.ProjectBoxLifecycle)
	if !ok {
		return ""
	}
	switch err := lifecycle.ReleaseProjectBoxes(ctx, recordedProjectBox(f)); {
	case err == nil:
		return ""
	case errors.Is(err, workstate.ErrProjectBoxUnmerged):
		return ReasonProjectBoxUnmerged
	case errors.Is(err, workstate.ErrProjectBoxDirty):
		return work.ReleaseTreeNotClean
	case errors.Is(err, workstate.ErrProjectBoxExtras):
		if dirty == "" {
			return work.ReleaseDirtyIgnored
		}
		return dirty
	default:
		return ReasonReleaseRefused
	}
}

// released records a release that is done and raises the generation of the folder binding, so a shell of the old one is stopped.
func (uc *BoxResources) released(ctx context.Context, workID string, st work.State) (string, error) {
	if _, err := uc.finish(ctx, workID, st, true, "", work.BoxFacts{}); err != nil {
		return "", err
	}
	return "", uc.book.BumpFolderGeneration(ctx, workID)
}

// Open makes the copy of a released work again from its branch, under a new generation. It returns the word of the refusal, or "" when the
// copy is active again.
func (uc *BoxResources) Open(ctx context.Context, workID string) (string, error) {
	st, err := uc.state(ctx, workID)
	if err != nil || st.Resource == nil {
		return work.ReleaseNotActive, err
	}
	if st.Trial.Active() && st.Resource.State == work.ResourceReleased {
		return work.ReleaseBlocked, nil
	}
	unlock := uc.lock(repoOf(st))
	defer unlock()
	if st, err = uc.state(ctx, workID); err != nil {
		return "", err
	}
	opID, err := uc.ids.NewID()
	if err != nil {
		return "", err
	}
	if st, err = uc.apply(ctx, workID, "resource-opening", opID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.BeginOpen(work.ResourceInput{CommandRef: opID, Origin: threadcore.OriginSystem, OpID: opID})
	}); err != nil {
		if code := work.RefusalCode(err); code != "" {
			return code, nil
		}
		return "", err
	}
	return uc.execOpen(ctx, workID, st)
}

// execOpen runs the disk side of an open the record names as pending, and is safe to run again (D-143 r4, r5): a directory is accepted as the
// result of this operation only when every proof holds.
func (uc *BoxResources) execOpen(ctx context.Context, workID string, st work.State) (string, error) {
	r := st.Resource
	f := r.Facts
	common := commonDirOf(f.GitDir)
	stop := func(reason string) (string, error) {
		_, err := uc.finish(ctx, workID, st, false, reason, work.BoxFacts{})
		return reason, err
	}
	if dev, ino, err := uc.disk.RepoIdentity(ctx, common); err != nil || dev != f.RepoDev || ino != f.RepoIno {
		return stop(work.BlockIdentityUnknown)
	}
	opened := func(id workstate.BoxIdentity) (string, error) {
		commit, err := uc.disk.Commit(ctx, common, f.Branch)
		if err != nil {
			commit = f.BaseCommit
		}
		nf := f
		nf.GitDir, nf.DirDev, nf.DirIno, nf.BaseCommit = id.GitDir, id.DirDev, id.DirIno, commit
		if _, err := uc.finish(ctx, workID, st, true, "", nf); err != nil {
			return "", err
		}
		return "", uc.book.BumpFolderGeneration(ctx, workID)
	}
	id, err := uc.disk.Identify(ctx, f.Path)
	switch {
	case err == nil:
		reg, rerr := uc.disk.Registered(ctx, common, f.Path)
		if rerr == nil && reg.Registered && id.BackLinked && id.RepoDev == f.RepoDev && id.RepoIno == f.RepoIno && id.Head == "refs/heads/"+f.Branch &&
			filepath.Dir(id.GitDir) == filepath.Join(common, "worktrees") && id.Op == OpMark(workID, r.Last.ID) {
			return opened(id)
		}
		return stop(work.BlockPathTaken)
	case errors.Is(err, workstate.ErrBoxMissing):
	default:
		return stop(work.BlockPathTaken)
	}
	reg, err := uc.disk.Registered(ctx, common, f.Path)
	if err != nil {
		return stop(work.BlockStaleRegistration)
	}
	if reg.Registered {
		if reg.Op != OpMark(workID, r.Last.ID) {
			return stop(work.BlockStaleRegistration)
		}
		if err := uc.disk.DropRegistration(ctx, common, f.Path); err != nil {
			return stop(work.BlockStaleRegistration)
		}
	}
	if has, err := uc.disk.HasBranch(ctx, common, f.Branch); err != nil || !has {
		return stop(work.ReleaseBranchMissing)
	}
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
		return stop(ReasonOpenFailed)
	}
	if err := uc.disk.Open(ctx, common, f.Path, f.Branch, OpMark(workID, r.Last.ID)); err != nil {
		return stop(ReasonOpenFailed)
	}
	nid, err := uc.disk.Identify(ctx, f.Path)
	if err != nil || nid.Head != "refs/heads/"+f.Branch {
		return stop(ReasonOpenFailed)
	}
	return opened(nid)
}

// Recover runs again what a restart or a lost answer left: a release or an open that stands as pending is executed again under the lock,
// a released copy that a task waits for is opened, and a finished work whose setting asks for it releases its clean copy. It also makes the
// record of the copies that have none. It returns the number of works it moved.
func (uc *BoxResources) Recover(ctx context.Context) (int, error) {
	ids, err := uc.book.Works(ctx)
	if err != nil {
		return 0, err
	}
	moved := 0
	for _, id := range ids {
		if ctx.Err() != nil {
			return moved, ctx.Err()
		}
		n, err := uc.recoverOne(ctx, id)
		if err != nil {
			uc.log.WarnContext(ctx, "work resource not settled", slog.String("work", id), slog.Any("error", err))
			continue
		}
		moved += n
	}
	return moved, nil
}

// recoverOne settles one work.
func (uc *BoxResources) recoverOne(ctx context.Context, workID string) (int, error) {
	if err := uc.EnsureRecorded(ctx, workID); err != nil {
		return 0, err
	}
	st, err := uc.state(ctx, workID)
	if err != nil || st.Resource == nil {
		return 0, err
	}
	switch st.Resource.State {
	case work.ResourceReleasing, work.ResourceOpening:
		unlock := uc.lock(repoOf(st))
		defer unlock()
		if st, err = uc.state(ctx, workID); err != nil {
			return 0, err
		}
		switch st.Resource.State {
		case work.ResourceReleasing:
			dirty := ""
			if st.Resource.AutoRelease {
				dirty = work.ReleaseDirtyIgnored
			}
			_, err = uc.execRelease(ctx, workID, st, dirty)
		case work.ResourceOpening:
			_, err = uc.execOpen(ctx, workID, st)
		default:
			return 0, nil
		}
		return 1, err
	case work.ResourceReleased:
		if st.Resource.Blocked == "" && st.WaitsForFolder() {
			_, err = uc.Open(ctx, workID)
			return 1, err
		}
	case work.ResourceActive:
		if !st.Trial.Active() && st.Resource.AutoRelease && st.Resource.Blocked == "" && len(st.Items) > 0 && !st.HasOpenTasks() {
			word, err := uc.Release(ctx, ReleaseRequest{WorkID: workID, Origin: threadcore.OriginSystem, Auto: true})
			if word != "" {
				uc.log.InfoContext(ctx, "copy not released on finish", slog.String("work", workID), slog.String("reason", word))
			}
			return 1, err
		}
	}
	return 0, nil
}

// Preview lists the child worktrees and local data the owner needs to see before a release, up to 20 entries and their total count.
func (uc *BoxResources) Preview(ctx context.Context, workID string) ([]workstate.BoxEntry, int, error) {
	st, err := uc.state(ctx, workID)
	if err != nil || st.Resource == nil || st.Resource.State != work.ResourceActive {
		return nil, 0, err
	}
	unlock := uc.lock(repoOf(st))
	defer unlock()
	current, err := uc.state(ctx, workID)
	if err != nil || current.Resource == nil || current.Resource.State != work.ResourceActive || current.Resource.Facts != st.Resource.Facts {
		return nil, 0, err
	}
	f := current.Resource.Facts
	var children []workstate.BoxEntry
	total := 0
	if lifecycle, ok := uc.disk.(workstate.ProjectBoxLifecycle); ok {
		children, total, err = lifecycle.PreviewProjectBoxes(ctx, recordedProjectBox(f), maxUntrackedShown)
		if err != nil {
			return nil, 0, err
		}
	}
	remaining := max(maxUntrackedShown-len(children), 0)
	more, count, err := uc.disk.Untracked(ctx, f.Path, max(remaining, 1))
	if err != nil {
		return nil, 0, err
	}
	return append(children, more[:min(remaining, len(more))]...), total + count, nil
}

// SetAutoRelease records the setting of the work that takes the copy away on finish.
func (uc *BoxResources) SetAutoRelease(ctx context.Context, workID string, on bool) error {
	if err := uc.EnsureRecorded(ctx, workID); err != nil {
		return err
	}
	id, err := uc.ids.NewID()
	if err != nil {
		return err
	}
	_, err = uc.apply(ctx, workID, "resource-setting", id, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.SetAutoRelease(work.ResourceInput{CommandRef: id, Origin: threadcore.OriginHuman, AutoRelease: on})
	})
	return err
}

// Recheck is the owner's "check the folder again": the identity of the directory is proven against the record, and when it is the one the
// record names the block is lifted. A directory that is not the recorded one keeps the block; a missing directory of a copy that is
// not active has none to check and lifts it too.
func (uc *BoxResources) Recheck(ctx context.Context, workID string) (string, error) {
	st, err := uc.state(ctx, workID)
	if err != nil || st.Resource == nil {
		return work.ReleaseNotActive, err
	}
	unlock := uc.lock(repoOf(st))
	defer unlock()
	if st, err = uc.state(ctx, workID); err != nil {
		return "", err
	}
	if st.Resource.State == work.ResourceActive {
		if _, word := uc.verify(ctx, st.Resource.Facts); word != "" {
			if work.IsBlockReason(word) {
				return word, uc.block(ctx, workID, word)
			}
			return word, nil
		}
	}
	id, err := uc.ids.NewID()
	if err != nil {
		return "", err
	}
	_, err = uc.apply(ctx, workID, "resource-unblock", id, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.UnblockResource(work.ResourceInput{CommandRef: id, Origin: threadcore.OriginHuman})
	})
	return "", err
}

// Rebind is the owner's "bind the folder again": the folder the work is bound to now (chosen through the ordinary choice of a folder) becomes the
// copy of the record, with a new identity and a new generation.
func (uc *BoxResources) Rebind(ctx context.Context, workID string) error {
	st, err := uc.state(ctx, workID)
	if err != nil || st.Resource == nil {
		return err
	}
	if st.Trial.Active() {
		decision, err := uc.trialDecision(ctx, st)
		if err != nil {
			return err
		}
		if decision != workbridgev1.TrialKept {
			return ErrFolderGate
		}
	}
	path, _, found, err := uc.book.Folder(ctx, workID)
	if err != nil || !found {
		return err
	}
	id, err := uc.disk.Identify(ctx, path)
	if err != nil || id.GitDir == "" || id.GitDir == id.CommonDir || !id.BackLinked {
		return fmt.Errorf("the folder is not a copy: %w", ErrFolderGate)
	}
	facts := st.Resource.Facts
	if st.Trial.Active() && (path != facts.Path || id.Head != "refs/heads/"+facts.Branch || id.RepoDev != facts.RepoDev || id.RepoIno != facts.RepoIno) {
		return ErrFolderGate
	}
	facts.Path, facts.GitDir, facts.RepoDev, facts.RepoIno, facts.DirDev, facts.DirIno = path, id.GitDir, id.RepoDev, id.RepoIno, id.DirDev, id.DirIno
	if branch, ok := strings.CutPrefix(id.Head, "refs/heads/"); ok {
		facts.Branch = branch
	}
	unlock := uc.lock(repoOf(st))
	defer unlock()
	if st.Project != nil && st.Project.Boxes && facts != st.Resource.Facts {
		if lifecycle, ok := uc.disk.(workstate.ProjectBoxLifecycle); ok {
			if _, total, err := lifecycle.PreviewProjectBoxes(ctx, recordedProjectBox(st.Resource.Facts), 0); err != nil || total > 0 {
				return fmt.Errorf("the previous Work box still owns project worktrees: %w", ErrFolderGate)
			}
		}
	}
	cid, err := uc.ids.NewID()
	if err != nil {
		return err
	}
	if _, err = uc.apply(ctx, workID, "resource-rebind", cid, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.UnblockResource(work.ResourceInput{CommandRef: cid, Origin: threadcore.OriginHuman, Facts: facts})
	}); err != nil {
		return err
	}
	return uc.book.BumpFolderGeneration(ctx, workID)
}

// block blocks the folder with the reason.
func (uc *BoxResources) block(ctx context.Context, workID, reason string) error {
	id, err := uc.ids.NewID()
	if err != nil {
		return err
	}
	_, err = uc.apply(ctx, workID, "resource-block", id, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.BlockResource(work.ResourceInput{CommandRef: id, Origin: threadcore.OriginSystem, Reason: reason})
	})
	return err
}

// CheckFolder proves the identity of the copy of an active work against its record, as the gate does after a restart: a directory that is
// not the recorded one blocks the folder. It returns ErrFolderGate when the folder is, or becomes, blocked.
func (uc *BoxResources) CheckFolder(ctx context.Context, workID string) error {
	st, err := uc.state(ctx, workID)
	if errors.Is(err, workstate.ErrUnknownWork) || (err == nil && st.Resource == nil) {
		return nil
	}
	if err != nil {
		return err
	}
	if st.Resource.State != work.ResourceActive || st.Resource.Blocked != "" {
		return uc.Admit(ctx, workID)
	}
	if _, word := uc.verify(ctx, st.Resource.Facts); word != "" && work.IsBlockReason(word) {
		if err := uc.block(ctx, workID, word); err != nil {
			return err
		}
		return ErrFolderGate
	}
	return nil
}
