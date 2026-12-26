package workruntime

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// InterruptedGit is what the continuation of an attempt that was cut off asks of git.
type InterruptedGit interface {
	workstate.ChangeReader
	workstate.OwnerMerger
	workstate.IndexLocks
}

// copyRuns is the part of the preparation that knows what runs in a copy; the jobs of the projects implement it.
type copyRuns interface {
	RunsIn(dir string) ([]projectjobs.Job, error)
	StopOf(ctx context.Context, dir string, is func(projectjobs.Request) bool) error
}

// Interrupted prepares the next attempt after one that was cut off (D-245): it tells the attempt what the previous one left, it keeps a second writer
// out of a copy until the previous one is gone, and it brings the version of the owner into the copy the team is asked to combine it with.
type Interrupted struct {
	workspace *Workspace
	facts     *AttemptFacts
	git       InterruptedGit

	mu    sync.Mutex
	notes map[string]readNote
	// combined is what the last look at the version of the owner told, by the work and the place of its journal.
	combined map[string]ownerNote
}

type readNote struct {
	at   int64
	text string
}

type ownerNote struct {
	seq  int64
	text string
}

// previousInterruptedAttempt finds the continuation of one item in the same list the Work schedule uses.
func previousInterruptedAttempt(st work.State, itemID string) work.Attempt {
	for _, att := range st.InterruptedItems() {
		if att.ItemID == itemID {
			return att
		}
	}
	return work.Attempt{}
}

const (
	// interruptedNoteBytes bounds one note; the work cuts it once more to the room of the context.
	interruptedNoteBytes = 4 << 10
	// interruptedNoteFresh is how long a note is not read again while its task waits for a place, in milliseconds.
	interruptedNoteFresh = 60_000
	// interruptedCalls bounds the calls a note lists.
	interruptedCalls = 20
	// runStopWait bounds one look at the runs that were asked to stop; the next pass of the delivery looks again.
	runStopWait = 2 * time.Second
)

// NewInterrupted wires the scenario to the copies of the works, to the facts of the attempts and to git.
func NewInterrupted(workspace *Workspace, facts *AttemptFacts, git InterruptedGit) *Interrupted {
	return &Interrupted{workspace: workspace, facts: facts, git: git, notes: map[string]readNote{}, combined: map[string]ownerNote{}}
}

// Prepare reads what a schedule tells the attempts it starts: the notes about the attempts that were cut off, the runs that are proved to be over, and
// the files the team has to combine with the version of the owner ("" when there are none). It runs before the transaction of the schedule.
func (uc *Interrupted) Prepare(ctx context.Context, st work.State, nowMs int64) (notes []work.InterruptedNote, ended []string, combine string) {
	if uc == nil || st.Stopped() || st.Hold != nil && nowMs > 0 && nowMs < st.Hold.UntilMs {
		return nil, nil, ""
	}
	ended = uc.facts.endedRuns(ctx, st)
	combine = uc.combineOwner(ctx, st)
	live := map[string]bool{}
	for _, att := range st.InterruptedItems() {
		live[att.ExecutionRequestID] = true
		uc.mu.Lock()
		known, ok := uc.notes[att.ExecutionRequestID]
		uc.mu.Unlock()
		if !ok || nowMs-known.at >= interruptedNoteFresh || nowMs < known.at {
			known = readNote{at: nowMs, text: uc.note(ctx, st, att, nowMs)}
			uc.mu.Lock()
			uc.notes[att.ExecutionRequestID] = known
			uc.mu.Unlock()
		}
		notes = append(notes, work.InterruptedNote{ExecutionRequestID: att.ExecutionRequestID, Text: known.text})
	}
	uc.forget(st, live)
	return notes, ended, combine
}

// forget drops the notes of the attempts of the work that no task waits after any more.
func (uc *Interrupted) forget(st work.State, live map[string]bool) {
	uc.mu.Lock()
	defer uc.mu.Unlock()
	for _, att := range st.Attempts {
		if !live[att.ExecutionRequestID] {
			delete(uc.notes, att.ExecutionRequestID)
		}
	}
}

// note writes for the next attempt of a task what the previous one left. It names files and commands, never their content.
func (uc *Interrupted) note(ctx context.Context, st work.State, att work.Attempt, nowMs int64) string {
	var b strings.Builder
	b.WriteString("Your previous attempt was cut off.")
	path, mode, _, err := uc.facts.folders.Folder(ctx, st.Work.ID)
	folder := workstate.WorkFolder{Path: path, Mode: mode}
	writes := err != nil || !workstate.AttemptEvidence(st, att.ExecutionRequestID, folder, nil, nil, false).NoWrite
	if writes {
		b.WriteString(" Nothing was rolled back: the folder holds what it did. Look at git diff first, keep what is right, fix what is not, and do not start over.")
	}
	b.WriteString("\n")
	calls, err := uc.facts.tools.ToolCalls(ctx, st.Work.ID)
	if err != nil {
		b.WriteString("The calls of its tools could not be read.\n")
	}
	var done []string
	for _, call := range calls {
		if call.ExecutionRequestID == att.ExecutionRequestID && call.External && (call.Outcome == workstate.ToolSucceeded || strings.HasPrefix(call.Outcome, telegramOutcomeConfirmed)) {
			done = append(done, call.ToolName)
		}
	}
	if len(done) > 0 {
		b.WriteString("Already done outside the copy, do not repeat: " + strings.Join(slices.Compact(done), ", ") + ".\n")
	}
	if list := lastCalls(att.ExecutionRequestID, calls, interruptedCalls); len(list) > 0 {
		b.WriteString("Commands it called, with their outcomes:\n- " + strings.Join(list, "\n- ") + "\n")
	}
	if writes {
		b.WriteString(uc.changes(ctx, st, att, folder, nowMs))
	}
	return cutLine(b.String(), interruptedNoteBytes)
}

// changes describes the files of the copy the attempt worked in.
func (uc *Interrupted) changes(ctx context.Context, st work.State, att work.Attempt, folder workstate.WorkFolder, nowMs int64) string {
	const unread = "Git of the folder could not be read, so its changes are not listed here: look at the files yourself.\n"
	if uc.git == nil {
		return unread
	}
	dir, shared := folder.Path, true
	if key, _ := attemptProjectBox(st, att.ExecutionRequestID, att.ItemID); key != "" {
		lane, err := uc.workspace.projectCheckFolder(ctx, st, att.ItemID)
		if err != nil {
			return unread
		}
		dir, shared = lane, false
	}
	if dir == "" {
		return unread
	}
	since := att.StartedAtMs
	if since <= 0 {
		since = nowMs // the start is not known, so no commit is said to be made after it
	}
	text, err := uc.git.ChangesSince(ctx, dir, since)
	if err != nil {
		return unread
	}
	if text == "" {
		return "Git shows no changes since it began.\n"
	}
	if shared {
		text = "Others work in this folder too: some of the changes may be theirs.\n" + text
	}
	return text
}

// writesTo reports an attempt the host gives a folder to write in.
func writesTo(st work.State, att work.Attempt) bool {
	return grantedWorkspace(st, att) == workbridgev1.WorkspaceWrite
}

// AdmitWriter reports whether an attempt that is about to start must wait because the copy it will write in is not free (D-245): a previous run may still
// be alive there, a command of the project still runs, or git was killed a moment ago. The runs of attempts that are over are stopped. The folder of an
// owner is not kept: the owner works there too.
func (uc *Interrupted) AdmitWriter(ctx context.Context, workID, executionID string) (waiting bool, err error) {
	if uc == nil {
		return false, nil
	}
	res := uc.workspace.resources
	st, err := res.state(ctx, workID)
	if err != nil {
		return false, err
	}
	att, ok := attemptOf(st, executionID)
	if !ok || att.Outcome != work.OutcomeOpen || !writesTo(st, att) || st.Resource == nil || !st.Resource.AdmitsFolder() {
		return false, nil
	}
	dir := st.Resource.Facts.Path
	lane, integrate := attemptProjectBox(st, executionID, att.ItemID)
	if integrate {
		return false, nil
	}
	if lane != "" {
		unlock := res.lock(repoOf(st))
		dir, err = uc.workspace.projects.ProjectBox(ctx, st.Resource.Facts.Path, projectBoxKey(st, lane), false)
		unlock()
		if err != nil {
			return false, nil //nolint:nilerr // a copy that is not there has no other writer; the start of the turn makes it or names the refusal
		}
	}
	others := false
	for _, other := range st.Attempts {
		if other.ExecutionRequestID == executionID || !writesTo(st, other) {
			continue
		}
		if key, _ := attemptProjectBox(st, other.ExecutionRequestID, other.ItemID); key != lane {
			continue
		}
		switch other.Outcome {
		case work.OutcomeOpen:
			others = true
		case work.OutcomeUnknownEffect:
			if uc.facts.ended(ctx, other.ExecutionRequestID) {
				continue
			}
			others = true
			if lane != "" || other.ItemID == att.ItemID {
				return true, nil
			}
		}
	}
	if busy, err := uc.runsLeft(ctx, st, dir); err != nil || busy {
		return busy, err
	}
	if others {
		return false, nil // the members of a team share the copy of an ordinary work, and git orders their commands
	}
	if word, err := res.shellWord(ctx, workID); err != nil || word != "" {
		return false, err
	}
	unlock := res.lock(repoOf(st))
	defer unlock()
	busy, err := uc.git.ClearIndexLock(ctx, dir)
	if err != nil {
		res.log.WarnContext(ctx, "the lock of git in a copy is not cleared", slog.String("work", workID), slog.String("error", err.Error()))
		return false, nil
	}
	return busy, nil
}

// runsLeft asks the runs of the attempts that are over to stop, and reports whether anything still runs in the copy. An installation is waited for by the
// preparation of the copy, which says so.
func (uc *Interrupted) runsLeft(ctx context.Context, st work.State, dir string) (bool, error) {
	runs, ok := uc.workspace.resources.preparation.(copyRuns)
	if !ok {
		return false, nil
	}
	left := func() (int, error) {
		jobs, err := runs.RunsIn(dir)
		return len(slices.DeleteFunc(jobs, func(j projectjobs.Job) bool { return j.Request.Kind == projectjobs.KindPrepare })), err
	}
	n, err := left()
	if err != nil || n == 0 {
		return false, err
	}
	wait, cancel := context.WithTimeout(ctx, runStopWait)
	defer cancel()
	// A run that does not end in time is seen by the second count.
	_ = runs.StopOf(wait, dir, func(r projectjobs.Request) bool {
		att, known := attemptOf(st, r.ExecutionID)
		return r.Kind != projectjobs.KindPrepare && (!known || att.Outcome != work.OutcomeOpen)
	})
	n, err = left()
	return n > 0, err
}

// combineOwner brings the committed version of the folder of the owner into the copy of an ordinary work whose result does not fit it, and names the
// files that hold both versions. The folder is only read. It waits until nobody writes in the copy.
func (uc *Interrupted) combineOwner(ctx context.Context, st work.State) string {
	if !uc.combines(st) {
		return ""
	}
	uc.mu.Lock()
	known, ok := uc.combined[st.Work.ID]
	uc.mu.Unlock()
	if ok && known.seq == st.NextSeq {
		return known.text
	}
	res := uc.workspace.resources
	text, err := uc.combineIn(ctx, res, st)
	if err != nil {
		if ctx.Err() == nil {
			res.log.WarnContext(ctx, "the version of the owner is not brought into the copy", slog.String("work", st.Work.ID), slog.String("error", err.Error()))
		}
		return ""
	}
	uc.mu.Lock()
	uc.combined[st.Work.ID] = ownerNote{seq: st.NextSeq, text: text}
	uc.mu.Unlock()
	return text
}

// combines reports a work with a task to give out, a result that does not fit the folder of its owner, and no writer in the copy.
func (uc *Interrupted) combines(st work.State) bool {
	if uc.git == nil || st.Resource == nil || !st.Resource.AdmitsFolder() || st.Resource.Result.State != work.ResultBlocked || st.Project != nil && st.Project.Boxes {
		return false
	}
	if slices.ContainsFunc(st.Attempts, func(a work.Attempt) bool {
		return (a.Outcome == work.OutcomeOpen || a.Outcome == work.OutcomeUnknownEffect) && writesTo(st, a)
	}) {
		return false
	}
	return slices.ContainsFunc(st.Items, func(it work.Item) bool { return it.State == work.ItemReady || it.State == work.ItemAccepted })
}

func (uc *Interrupted) combineIn(ctx context.Context, res *BoxResources, before work.State) (string, error) {
	unlock := res.lock(repoOf(before))
	defer unlock()
	if word, err := res.shellWord(ctx, before.Work.ID); err != nil || word != "" {
		return "", err
	}
	if runs, ok := res.preparation.(copyRuns); ok {
		if jobs, err := runs.RunsIn(before.Resource.Facts.Path); err != nil || len(jobs) > 0 {
			return "", err
		}
	}
	place, ok := resultPlace(before)
	if !ok {
		return "", nil
	}
	merge, _, err := uc.git.MergeOwnerIntoBox(ctx, place, func(ctx context.Context) error {
		now, err := res.state(ctx, before.Work.ID)
		if err != nil {
			return err
		}
		if !uc.combines(now) || now.Resource.Facts != before.Resource.Facts {
			return ErrFolderGate
		}
		return nil
	})
	if err != nil || len(merge.Unresolved) == 0 {
		return "", err
	}
	shown := merge.Unresolved[:min(len(merge.Unresolved), interruptedCalls)]
	text := "The owner changed the same places of the project meanwhile. The computer brought the owner's committed version into this copy. These files hold both versions now, " +
		"with conflict markers or as a second file beside them. Keep what both sides wanted, then remove the markers and the second files; until then the result cannot be transferred:\n- " +
		strings.Join(shown, "\n- ")
	if more := len(merge.Unresolved) - len(shown); more > 0 {
		text += fmt.Sprintf("\n- and more: %d", more)
	}
	return cutLine(text, interruptedNoteBytes), nil
}

// withCombineNote puts the files that wait for a decision before what the computer tells the roles that write in the copy.
func withCombineNote(st work.State, notes []work.RoleToolsNote, text string) []work.RoleToolsNote {
	if text == "" {
		return notes
	}
	seen := map[string]bool{}
	for _, p := range st.Work.Participants {
		for _, g := range p.RoleGrants {
			if g.Workspace != workbridgev1.WorkspaceWrite || seen[g.Key] {
				continue
			}
			seen[g.Key] = true
			if i := slices.IndexFunc(notes, func(n work.RoleToolsNote) bool { return n.Role == g.Key }); i >= 0 {
				notes[i].Text = text + "\n\n" + notes[i].Text
			} else {
				notes = append(notes, work.RoleToolsNote{Role: g.Key, Text: text})
			}
		}
	}
	return notes
}
