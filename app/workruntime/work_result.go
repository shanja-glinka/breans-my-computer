package workruntime

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Words of the refusals of an open, besides the words of the domain (work.Result*).
const (
	// ReasonPageMissing is a result without a page index.html at its top.
	ReasonPageMissing = "page_missing"
	// ReasonShotMissing is a result no check looked at a page of.
	ReasonShotMissing = "shot_missing"
	// ReasonDesktopUnavailable is a computer that could not open a folder or a page: it has no desktop session.
	ReasonDesktopUnavailable = "desktop_unavailable"
)

// resultPage is the one page this computer opens for the owner, at the top of the project.
const resultPage = "index.html"

// PageShots finds a picture by the attempt that took it or the tree it saw.
type PageShots interface {
	LatestShot(workID, execution, root, tree string) (path string, at time.Time, ok bool)
}

// ResultShots also knows the current copy and can take its picture without a participant.
type ResultShots interface {
	PageShots
	ResultTree(ctx context.Context, folder string) string
	TakeShot(ctx context.Context, workID, folder, tree string) bool
}

// WorkResults owns the result of a work on the computer of its owner (D-224 items 5 and 6): it asks git what the copy holds for the folder of the
// owner, records the answer so the site shows it, and transfers, returns, shows and opens the result at the word of the owner. Git is the source of
// the truth: a restart computes everything again. It shares the lock of the repository with the resources of the works, which own it.
type WorkResults struct {
	boxes  *BoxResources
	git    workstate.ResultGit
	shots  ResultShots
	opener workstate.DesktopOpener
	log    *slog.Logger

	mu sync.Mutex
	// seen is what the last answer of git about a work rested on; without a change git is not asked again.
	seen map[string]resultSeen
	// opened is the last command that opened something of a work, so a repeated delivery opens no second window.
	opened map[string]string
}

type resultSeen struct {
	seq                 int64
	mark, version, tree string
}

// NewWorkResults wires the scenario. shots and opener may be nil: there is no picture then, and nothing is opened.
func NewWorkResults(boxes *BoxResources, git workstate.ResultGit, shots ResultShots, opener workstate.DesktopOpener, log *slog.Logger) *WorkResults {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &WorkResults{boxes: boxes, git: git, shots: shots, opener: opener, log: log, seen: map[string]resultSeen{}, opened: map[string]string{}}
}

// resultPlace returns where the result of the work lies; false for a work whose copy was not made beside a folder of the owner.
func resultPlace(st work.State) (workstate.ResultPlace, bool) {
	r := st.Resource
	if r == nil || r.Facts.Path == "" {
		return workstate.ResultPlace{}, false
	}
	repo, _, ok := boxSource(r.Facts.Path, st.Work.ID)
	if !ok {
		return workstate.ResultPlace{}, false
	}
	p := workstate.ResultPlace{
		WorkID: st.Work.ID, Branch: r.Facts.Branch, BaseCommit: r.Facts.BaseCommit, Folder: repo, RepoDev: r.Facts.RepoDev, RepoIno: r.Facts.RepoIno,
	}
	if r.State != work.ResourceReleased {
		p.Copy = r.Facts.Path
	}
	return p, true
}

// Refresh asks git about the result of every work whose journal moved since the last answer and records the answers; with all it also looks whether
// the owner changed the project meanwhile. A failure of one work is logged and the next pass tries it again.
func (uc *WorkResults) Refresh(ctx context.Context, all bool) error {
	ids, err := uc.boxes.book.ResourceWorks(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := uc.refresh(ctx, id, all); err != nil && ctx.Err() == nil {
			uc.log.WarnContext(ctx, "result of a work not computed", slog.String("work", id), slog.Any("error", err))
		}
	}
	return nil
}

func (uc *WorkResults) refresh(ctx context.Context, workID string, all bool) error {
	st, err := uc.boxes.state(ctx, workID)
	if err != nil {
		return err
	}
	place, ok := resultPlace(st)
	if !ok {
		return nil
	}
	if !st.TeamFinished() {
		if all && st.Trial.Active() && st.Resource.State == work.ResourceActive && st.ReleaseRefusal() == "" {
			decision, err := uc.boxes.trialDecision(ctx, st)
			if err != nil {
				return err
			}
			if decision == workbridgev1.TrialRetired {
				_, err = uc.boxes.Release(ctx, ReleaseRequest{WorkID: workID, Origin: threadcore.OriginSystem, Auto: true, trial: true})
				return err
			}
		}
		if old := st.Resource.Result; old.State != work.ResultNone && (old.Reason != work.ResultTeamWorking || old.Shot) {
			old.Reason, old.Paths, old.CanApply, old.CanReturn = work.ResultTeamWorking, "", false, false
			old.Shot = false
			return uc.record(ctx, workID, st, old, "", "")
		}
		return nil
	}
	uc.mu.Lock()
	seen := uc.seen[workID]
	uc.mu.Unlock()
	if !all && seen.seq == st.NextSeq {
		return nil
	}
	var decision string
	if st.Trial.Active() {
		decision, err = uc.boxes.trialDecision(ctx, st)
		if err != nil {
			return err
		}
		if (decision == workbridgev1.TrialKept || decision == workbridgev1.TrialRetired) && st.Resource.State == work.ResourceActive && all {
			word, err := uc.boxes.Release(ctx, ReleaseRequest{WorkID: workID, Origin: threadcore.OriginSystem, Auto: true, trial: true})
			if err != nil {
				return err
			}
			if word == "" {
				return uc.refresh(ctx, workID, false)
			}
			uc.log.InfoContext(ctx, "trial copy retained", slog.String("work", workID), slog.String("reason", word))
		}
	}
	mark, err := uc.git.ResultMark(ctx, place)
	if err != nil {
		return err
	}
	if st.Trial.Active() {
		mark += "|" + decision
	}
	if seen.seq == st.NextSeq && seen.mark == mark && seen.tree == uc.resultTree(ctx, st, place) {
		return nil
	}
	unlock := uc.boxes.lock(repoOf(st))
	defer unlock()
	if st, err = uc.boxes.state(ctx, workID); err != nil {
		return err
	}
	if place, ok = resultPlace(st); !ok || !st.TeamFinished() || st.Resource.State == work.ResourceReleasing || st.Resource.State == work.ResourceOpening {
		return nil // the next pass sees the new state
	}
	view, err := uc.git.Result(ctx, place)
	if err != nil {
		return err
	}
	if st.Trial.Active() && decision != workbridgev1.TrialKept {
		view.CanApply = false
	}
	return uc.recordView(ctx, st, place, view, mark)
}

// resultTree identifies only the team's own copy. A transfer never grants a browser access to the owner's folder.
func (uc *WorkResults) resultTree(ctx context.Context, st work.State, place workstate.ResultPlace) string {
	if uc.shots == nil || place.Copy == "" || !st.Resource.AdmitsFolder() {
		return ""
	}
	return uc.shots.ResultTree(ctx, place.Copy)
}

// recordView publishes the card before starting a missing picture. A later pass picks up a completed picture.
func (uc *WorkResults) recordView(ctx context.Context, st work.State, place workstate.ResultPlace, v workstate.ResultView, mark string) error {
	tree := uc.resultTree(ctx, st, place)
	r := uc.recordOf(place, v, tree)
	if err := uc.record(ctx, place.WorkID, st, r, mark, tree); err != nil {
		return err
	}
	if !st.Trial.Active() && tree != "" && r.Version != "" && r.Page && !r.Shot {
		go uc.takeShot(ctx, place, tree)
	}
	return nil
}

// takeShot runs beside the result loop and never holds the repository lock.
func (uc *WorkResults) takeShot(ctx context.Context, place workstate.ResultPlace, tree string) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if uc.shots.TakeShot(ctx, place.WorkID, place.Copy, tree) {
		uc.mu.Lock()
		if uc.seen[place.WorkID].tree == tree {
			delete(uc.seen, place.WorkID)
		}
		uc.mu.Unlock()
	}
}

// recordOf makes the record of a view using only names that can be shown.
func (uc *WorkResults) recordOf(place workstate.ResultPlace, v workstate.ResultView, tree string) work.BoxResult {
	if v.State == work.ResultNone {
		return work.BoxResult{}
	}
	paths := make([]string, 0, len(v.Paths))
	for _, p := range v.Paths {
		paths = append(paths, shownPath(p))
	}
	out := work.BoxResult{
		State: v.State, Reason: v.Reason, Version: v.Version, Folder: shownName(filepath.Base(place.Folder)), Paths: strings.Join(paths, "\n"),
		Files: v.Files, Added: v.Added, Removed: v.Removed, CanApply: v.CanApply, CanReturn: v.CanReturn,
	}
	root := resultRoot(place, v.State)
	_, out.Page = pageOf(root)
	if tree != "" && v.Version != "" {
		_, _, out.Shot = uc.shots.LatestShot(place.WorkID, "", root, tree)
	}
	return out
}

// shownPath makes a path inside the project fit one line of a record.
func shownPath(path string) string {
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return '?'
		}
		return r
	}, path)
	if len(clean) > workbridgev1.MaxWorkResultPathBytes {
		// The end of a path names the file.
		clean = strings.ToValidUTF8(clean[len(clean)-workbridgev1.MaxWorkResultPathBytes:], "")
	}
	return clean
}

// record stores the result when it is another one, and remembers what it rests on.
func (uc *WorkResults) record(ctx context.Context, workID string, st work.State, r work.BoxResult, mark, tree string) error {
	if st.Resource.Result != r {
		next, err := uc.boxes.apply(ctx, workID, "resource-result", r.Version, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.RecordBoxResult("result-"+workID, r)
		})
		if err != nil {
			return err
		}
		st = next
	}
	uc.mu.Lock()
	uc.seen[workID] = resultSeen{seq: st.NextSeq, mark: mark, version: r.Version, tree: tree}
	uc.mu.Unlock()
	return nil
}

// Apply transfers the result of the version into the folder of the owner. It returns the word of a refusal, or "" when the result is there; already
// tells that an earlier command did it.
func (uc *WorkResults) Apply(ctx context.Context, workID, version string) (word string, already bool, err error) {
	return uc.step(ctx, workID, version, true)
}

// Return takes the last transfer back; what the owner did after it stays.
func (uc *WorkResults) Return(ctx context.Context, workID, version string) (word string, already bool, err error) {
	return uc.step(ctx, workID, version, false)
}

func (uc *WorkResults) step(ctx context.Context, workID, version string, transfer bool) (word string, already bool, err error) {
	st, err := uc.boxes.state(ctx, workID)
	if err != nil {
		return "", false, err
	}
	if _, ok := resultPlace(st); !ok {
		return work.ResultNoCopy, false, nil
	}
	unlock := uc.boxes.lock(repoOf(st))
	defer unlock()
	if st, err = uc.boxes.state(ctx, workID); err != nil {
		return "", false, err
	}
	place, ok := resultPlace(st)
	switch {
	case !ok:
		return work.ResultNoCopy, false, nil
	case !st.TeamFinished():
		return work.ResultTeamWorking, false, nil
	case st.Resource.State == work.ResourceReleasing || st.Resource.State == work.ResourceOpening || st.Resource.Blocked != "":
		return work.ReleaseBlocked, false, nil
	}
	if st.Trial.Active() && transfer {
		decision, err := uc.boxes.trialDecision(ctx, st)
		if err != nil {
			return "", false, err
		}
		if decision != workbridgev1.TrialKept {
			return work.ReleaseBlocked, false, nil
		}
	}
	move := uc.git.ReturnResult
	if transfer {
		move = uc.git.ApplyResult
	}
	done, err := move(ctx, place, version)
	if err != nil {
		return "", false, err
	}
	uc.log.InfoContext(ctx, "result of a work", slog.String("work", workID), slog.Bool("transfer", transfer), slog.String("reason", done.Reason), slog.Bool("already", done.Already))
	uc.after(ctx, workID, st, place, done, transfer)
	return done.Reason, done.Already, nil
}

// after records what the step left. The step stands in git whatever becomes of the record, so a failure here is left to the next pass.
func (uc *WorkResults) after(ctx context.Context, workID string, st work.State, place workstate.ResultPlace, done workstate.ResultStep, transfer bool) {
	view, err := uc.git.Result(ctx, place)
	mark := ""
	if err == nil {
		mark, err = uc.git.ResultMark(ctx, place)
	}
	if err == nil {
		switch done.Reason {
		case "", work.ResultChanged, work.ResultNothing:
		default:
			view.Reason, view.Paths = done.Reason, done.Paths
			if transfer {
				view.State = work.ResultBlocked
			}
		}
		err = uc.recordView(ctx, st, place, view, mark)
	}
	if err != nil && ctx.Err() == nil {
		uc.log.WarnContext(ctx, "result of a work not recorded after a step", slog.String("work", workID), slog.Any("error", err))
	}
}

// Changes lists the files of the result with their diffs, or one file when path names it. The word is the reason there is nothing to read.
func (uc *WorkResults) Changes(ctx context.Context, workID, path string) (workstate.ResultChanges, string, error) {
	st, err := uc.boxes.state(ctx, workID)
	if errors.Is(err, workstate.ErrUnknownWork) {
		return workstate.ResultChanges{}, work.ResultNoCopy, nil
	}
	if err != nil {
		return workstate.ResultChanges{}, "", err
	}
	place, ok := resultPlace(st)
	if !ok {
		return workstate.ResultChanges{}, work.ResultNoCopy, nil
	}
	unlock := uc.boxes.lock(repoOf(st))
	defer unlock()
	out, err := uc.git.ResultChanges(ctx, place, path)
	if errors.Is(err, workstate.ErrResultUnavailable) {
		return workstate.ResultChanges{}, work.ResultFolderMissing, nil
	}
	return out, "", err
}

// Shot returns the picture of the page the last successful check looked at, reduced to fit one answer.
func (uc *WorkResults) Shot(ctx context.Context, workID string) (workstate.ResultShot, string, error) {
	if uc.shots == nil {
		return workstate.ResultShot{}, ReasonShotMissing, nil
	}
	st, err := uc.boxes.state(ctx, workID)
	if err != nil {
		return workstate.ResultShot{}, ReasonShotMissing, nil
	}
	place, ok := resultPlace(st)
	if !ok || !st.TeamFinished() || !st.Resource.Result.Shot {
		return workstate.ResultShot{}, ReasonShotMissing, nil
	}
	uc.mu.Lock()
	seen := uc.seen[workID]
	uc.mu.Unlock()
	if seen.tree == "" || seen.version != st.Resource.Result.Version || seen.tree != uc.resultTree(ctx, st, place) {
		return workstate.ResultShot{}, ReasonShotMissing, nil
	}
	path, at, ok := uc.shots.LatestShot(workID, "", resultRoot(place, st.Resource.Result.State), seen.tree)
	if !ok {
		return workstate.ResultShot{}, ReasonShotMissing, nil
	}
	picture, err := reducedPicture(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return workstate.ResultShot{}, ReasonShotMissing, nil
		}
		return workstate.ResultShot{}, "", err
	}
	return workstate.ResultShot{JPEG: picture, At: at}, "", nil
}

// Open opens the folder of the result, or its page index.html, on this computer: the folder of the owner once the result is there, the copy
// before that, and the work folder of a work without a copy. Nothing outside them is ever opened.
func (uc *WorkResults) Open(ctx context.Context, workID, commandID, target string) (string, error) {
	st, err := uc.boxes.state(ctx, workID)
	if err != nil {
		return "", err
	}
	root := ""
	if place, ok := resultPlace(st); ok {
		root = resultRoot(place, st.Resource.Result.State)
		dev, ino, err := uc.boxes.disk.RepoIdentity(ctx, root)
		if err != nil || dev != place.RepoDev || ino != place.RepoIno {
			return work.ResultFolderMissing, nil
		}
	} else {
		path, mode, found, err := uc.boxes.book.Folder(ctx, workID)
		if err != nil {
			return "", err
		}
		if !found || path == "" || mode == workbridgev1.WorkspaceNone {
			return work.ResultFolderMissing, nil
		}
		root = path
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return work.ResultFolderMissing, nil
	}
	path := root
	if target == workbridgev1.OpenResultPage {
		page, ok := pageOf(root)
		if !ok {
			return ReasonPageMissing, nil
		}
		path = page
	}
	uc.mu.Lock()
	repeated := uc.opened[workID] == commandID
	uc.opened[workID] = commandID
	uc.mu.Unlock()
	if repeated {
		return "", nil
	}
	if uc.opener == nil {
		return ReasonDesktopUnavailable, nil
	}
	if err := uc.opener.Open(ctx, path); err != nil {
		uc.log.WarnContext(ctx, "result of a work not opened", slog.String("work", workID), slog.Any("error", err))
		return ReasonDesktopUnavailable, nil
	}
	return "", nil
}

// resultRoot is the folder that holds the result now.
func resultRoot(place workstate.ResultPlace, state string) string {
	if state == work.ResultApplied || place.Copy == "" {
		return place.Folder
	}
	return place.Copy
}

// pageOf returns the page at the top of the project: a regular file, never a link that leads elsewhere.
func pageOf(root string) (string, bool) {
	page := filepath.Join(root, resultPage)
	info, err := os.Lstat(page)
	return page, err == nil && info.Mode().IsRegular()
}
