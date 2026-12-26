package workruntime

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// FolderOutcome counts what one pass over the folder requests did. Active is what Core said: an owner's site is waiting for
// answers, so the caller polls again soon. Remote is the first failure of Core in the pass; a request whose answer failed is
// not asked again, because Core handed it out once and its asker gives up by itself.
type FolderOutcome struct {
	Served int
	Active bool
	Remote error
}

// FolderRequests serves the folder requests that the owner's site puts to this computer through Core (IMPL-070, D-127): it
// lists directories, creates one, sets the folder of a work that is not registered yet and opens the system folder dialog.
// The computer remembers a project choice locally for the team request. Refusals carry a fixed word and never a path.
//
// A work that is registered already changes its folder only with its registration (register --assembly --workspace), which
// checks the folder against the registration queue and the policy history of Core. The exchange does not duplicate that: for a
// registered work a choice is refused with the reason work_registered, and the owner uses the terminal command.
type FolderRequests struct {
	brief  projectBriefReader
	stack  StackReader
	link   workstate.FolderLink
	browse *BrowseFolder
	create *CreateFolder
	set    *SetWorkFolder
	dialog workstate.FolderDialog
	// tools lists the tools of the roles of a work for a tools request; nil answers such a request as failed.
	tools *ToolAdmin
	// preview answers a box request: what a release of the copy would take away and how the terminal stands; nil answers it as failed.
	preview BoxPreviewer
	// results answers the questions about the result of a work; nil answers them as failed.
	results ResultReader
	// box makes the worktree of a choose request that asks for a box; nil refuses such a request as box_failed.
	box workstate.BoxGit
	// book, noteStatus, works and starter serve the notes of earlier works; nil serves none (WithNotes).
	book       workstate.NoteBook
	noteStatus workstate.NoteStatusStore
	works      workstate.Store
	starter    workstate.BoxStarter
	// log receives what only the owner of this computer can act on (a box left on the disk); nil logs nothing.
	log *slog.Logger
	// wg tracks the dialogs in flight; they answer on their own, because a person may take minutes to choose.
	wg sync.WaitGroup
	// dialogBusy allows one dialog at a time: a computer has one desktop. It is held while the dialog is open, not while its
	// answer is being delivered.
	dialogBusy chan struct{}
	// retryFirst and retryMax are the first and the longest wait between two deliveries of a dialog answer that Core did not take.
	retryFirst, retryMax time.Duration
}

// Defaults of the delivery of a dialog answer.
const (
	defaultAnswerRetryFirst = time.Second
	defaultAnswerRetryMax   = 30 * time.Second
)

// NewFolderRequests wires the scenario to the link to Core, the folder store (it knows the folders of the other works and
// stores a chosen one), the store of the works (to tell a registered work) and the policy of the folder check. The dialog is
// optional: without one a dialog request is refused as unavailable.
func NewFolderRequests(link workstate.FolderLink, folders FolderChooser, states workstate.Store, policy FolderPolicy, dialog workstate.FolderDialog) *FolderRequests {
	return &FolderRequests{
		link: link, browse: NewBrowseFolder(folders, policy), create: NewCreateFolder(folders, policy),
		set: NewSetWorkFolder(folders, states, policy), dialog: dialog, dialogBusy: make(chan struct{}, 1),
		retryFirst: defaultAnswerRetryFirst, retryMax: defaultAnswerRetryMax,
	}
}

// StackReader describes a local folder using only closed-list technologies and runners.
type StackReader func(folder string) *workbridgev1.FolderStack

// inspect reads a requested stack when the computer has a reader.
func (read StackReader) inspect(dir string, requested bool) *workbridgev1.FolderStack {
	if !requested || read == nil {
		return nil
	}
	return read(dir)
}

// WithStack sets the reader for the current and chosen folders. It returns the receiver.
func (uc *FolderRequests) WithStack(read StackReader) *FolderRequests {
	uc.stack = read
	return uc
}

// WithAnswerRetry sets the first and the longest wait between two deliveries of a dialog answer that Core did not take (the wait
// doubles from the first up to the longest). A value of zero or less keeps the default. It returns the receiver.
func (uc *FolderRequests) WithAnswerRetry(first, longest time.Duration) *FolderRequests {
	if first > 0 {
		uc.retryFirst = first
	}
	if longest > 0 {
		uc.retryMax = longest
	}
	return uc
}

// WithRoleTools lets the scenario answer the tools requests of the owner's site (IMPL-070 B5b, D-129 items 3, 5 and 7) from the
// tools of this computer. The answer is a read: role, tool name, whether it changes state, the owner's decision and the first
// characters of the fingerprint, never the command. It returns the receiver.
func (uc *FolderRequests) WithRoleTools(admin *ToolAdmin) *FolderRequests {
	uc.tools = admin
	return uc
}

// BoxPreviewer is what the scenario of the resources tells for the warning before a release (IMPL-071, D-143).
type BoxPreviewer interface {
	// Preview lists up to 20 top-level entries of the copy that git does not track or ignores, with their sizes, and how many there are.
	Preview(ctx context.Context, workID string) ([]workstate.BoxEntry, int, error)
	// TerminalState returns none, starting, open or unknown (workbridgev1.BoxTerminal*).
	TerminalState(ctx context.Context, workID string) (string, error)
}

// WithBoxPreview lets the scenario answer the box requests of the owner's site from the resources of this computer. It returns the receiver.
func (uc *FolderRequests) WithBoxPreview(p BoxPreviewer) *FolderRequests {
	uc.preview = p
	return uc
}

// Wait blocks until every dialog opened by Execute has answered; a caller that shuts down waits for it after cancelling its
// context, which closes the dialogs.
func (uc *FolderRequests) Wait() { uc.wg.Wait() }

// Execute polls Core once and serves each request it handed out. A failure of the poll or of an answer is in the outcome, not
// an error: Core asks again by itself.
func (uc *FolderRequests) Execute(ctx context.Context) (FolderOutcome, error) {
	poll, err := uc.link.PollFolders(ctx, workbridgev1.MaxFolderRequestsPerPoll)
	if err != nil {
		return FolderOutcome{Remote: err}, nil
	}
	out := FolderOutcome{Active: poll.Active}
	for _, req := range poll.Requests {
		if req.Kind == workbridgev1.FolderKindDialog {
			uc.startDialog(ctx, req)
			out.Served++
			continue
		}
		if err := uc.link.AnswerFolder(ctx, uc.serve(ctx, req)); err != nil && out.Remote == nil {
			out.Remote = err
		}
		out.Served++
	}
	return out, nil
}

// serve answers one request that is not a dialog.
func (uc *FolderRequests) serve(ctx context.Context, req workstate.FolderRequest) workstate.FolderAnswer {
	ans := workstate.FolderAnswer{ID: req.ID, WorkID: req.WorkID}
	switch req.Kind {
	case workbridgev1.FolderKindList:
		res, err := uc.browse.Execute(ctx, BrowseRequest{WorkID: req.WorkID, Input: req.Input})
		if err != nil {
			return refuseFolder(ans, err)
		}
		l := listingOf(res)
		l.Current.Stack = uc.stack.inspect(res.Dir, req.WantStack)
		l.Notes = uc.notesOf(ctx, res.Dir, req.WorkID, res.Current)
		return okListing(ans, l)
	case workbridgev1.FolderKindCreate:
		realPath, err := uc.create.Execute(ctx, CreateRequest{WorkID: req.WorkID, Parent: req.Parent, Name: req.Name})
		if err != nil {
			return refuseFolder(ans, err)
		}
		// The new directory is empty: its listing is itself, shown as the current directory with no entries.
		cur := uc.describe(realPath)
		return okListing(ans, &workstate.FolderListing{Dir: realPath, Current: cur, Entries: []workstate.FolderEntry{}})
	case workbridgev1.FolderKindChoose:
		if req.Box {
			return uc.chooseBox(ctx, ans, req.Path, req.Mode, boxContinue{from: req.ContinueFrom, startFromCurrent: req.StartFromCurrent}, req.WantStack)
		}
		return uc.choose(ctx, ans, req.Path, req.Mode, req.WantStack)
	case workbridgev1.FolderKindTools:
		return uc.roleTools(ctx, ans)
	case workbridgev1.FolderKindNote:
		return uc.noteStatusOf(ctx, ans)
	case workbridgev1.FolderKindBox:
		return uc.boxPreview(ctx, ans)
	case workbridgev1.FolderKindResult, workbridgev1.FolderKindResultShot:
		return uc.resultOf(ctx, ans, req)
	case workbridgev1.FolderKindProject:
		return uc.projectBrief(ctx, ans, req)
	}
	return refuseWord(ans, workbridgev1.FolderReasonInvalid)
}

// boxPreview answers a box request with the entries of the copy a release would remove, as names inside the copy (a name that cannot be shown
// has its control characters replaced and is cut), and the state of the terminal. A copy that is not active has nothing to list: the answer is empty.
func (uc *FolderRequests) boxPreview(ctx context.Context, ans workstate.FolderAnswer) workstate.FolderAnswer {
	if uc.preview == nil {
		return refuseWord(ans, workbridgev1.FolderReasonFailed)
	}
	entries, total, err := uc.preview.Preview(ctx, ans.WorkID)
	if err != nil {
		return refuseWord(ans, workbridgev1.FolderReasonFailed)
	}
	terminal, err := uc.preview.TerminalState(ctx, ans.WorkID)
	if err != nil {
		return refuseWord(ans, workbridgev1.FolderReasonFailed)
	}
	out := workstate.FolderBoxPreview{Total: max(total, len(entries)), Terminal: terminal, Entries: make([]workstate.FolderBoxEntry, 0, len(entries))}
	for _, e := range entries[:min(len(entries), workbridgev1.MaxFolderBoxEntries)] {
		out.Entries = append(out.Entries, workstate.FolderBoxEntry{Name: shownName(e.Name), Bytes: max(e.Bytes, 0), Dir: e.Dir, Ignored: e.Ignored})
	}
	out.Total = max(out.Total, len(out.Entries))
	ans.Outcome, ans.Box = workstate.FolderOK, &out
	return ans
}

// shownName makes the name of an entry fit the contract: a control character becomes a question mark, a separator an underscore, and the
// name is cut at the bound; an empty name is a single dot, so the line still shows that something is there.
func shownName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == '/' || r == '\\':
			b.WriteRune('_')
		case unicode.IsControl(r) || r == utf8.RuneError:
			b.WriteRune('?')
		default:
			b.WriteRune(r)
		}
		if b.Len() >= workbridgev1.MaxFolderNameBytes-4 {
			break
		}
	}
	if b.Len() == 0 {
		return "."
	}
	return b.String()
}

// roleTools answers a tools request with the tools of the roles of the work as the owner sees them in the terminal, without
// the command. A failure of the store is the reason failed; its text could name a path.
func (uc *FolderRequests) roleTools(ctx context.Context, ans workstate.FolderAnswer) workstate.FolderAnswer {
	if uc.tools == nil {
		return refuseWord(ans, workbridgev1.FolderReasonFailed)
	}
	views, err := uc.tools.List(ctx, ans.WorkID)
	if err != nil {
		return refuseWord(ans, workbridgev1.FolderReasonFailed)
	}
	list := make([]workstate.FolderToolState, 0, len(views))
	for _, v := range views {
		list = append(list, workstate.FolderToolState{
			Role: v.Role, Name: v.Name, ChangesState: v.ChangesState, State: v.State,
			Digest: v.Digest[:min(len(v.Digest), workbridgev1.FolderToolDigestChars)],
		})
	}
	ans.Outcome, ans.Tools = workstate.FolderOK, &list
	return ans
}

// choose sets the folder of a work that is not registered yet. An empty mode is write. A registered work is refused with the
// reason work_registered.
func (uc *FolderRequests) choose(ctx context.Context, ans workstate.FolderAnswer, path, mode string, wantStack bool) workstate.FolderAnswer {
	if mode == "" {
		mode = workbridgev1.WorkspaceWrite
	}
	view, err := uc.set.Execute(ctx, FolderRequest{WorkID: ans.WorkID, Path: path, Mode: mode})
	switch {
	case errors.Is(err, ErrFolderWorkRegistered):
		return refuseWord(ans, workbridgev1.FolderReasonWorkRegistered)
	case err != nil:
		return refuseFolder(ans, err)
	}
	cur := uc.describe(view.Path)
	ans.Outcome = workstate.FolderOK
	ans.Folder = &workstate.FolderChoice{Name: filepath.Base(view.Path), Mode: view.Mode, Repo: cur.Repo, Docs: cur.Docs, Stack: uc.stack.inspect(view.Path, wantStack)}
	return ans
}

// describe tells what marks the directory as a project. It only looks at the directory; its reason is not used here, because
// the folder was checked by the scenario that returned it.
func (uc *FolderRequests) describe(dir string) workstate.FolderEntry {
	e := uc.browse.entry(dir, filepath.Base(dir), nil)
	return workstate.FolderEntry{Name: e.Name, Reason: e.Reason, Repo: e.Repo, Docs: e.Docs}
}

// startDialog opens the system dialog in the background and answers when the person has chosen or closed it, however long that
// takes. Only one dialog is open at a time; a second request while one is open is refused as busy. The answer is delivered by
// [FolderRequests.deliver], which tries again until Core takes it or the process stops: the folder is already set on this
// computer when the answer is made, and Core records its name only from the answer.
func (uc *FolderRequests) startDialog(ctx context.Context, req workstate.FolderRequest) {
	ans := workstate.FolderAnswer{ID: req.ID, WorkID: req.WorkID}
	if uc.dialog == nil {
		uc.wg.Go(func() { uc.deliver(ctx, refuseWord(ans, workbridgev1.FolderReasonDialogUnavailable)) })
		return
	}
	select {
	case uc.dialogBusy <- struct{}{}:
	default:
		uc.wg.Go(func() { uc.deliver(ctx, refuseWord(ans, workbridgev1.FolderReasonDialogBusy)) })
		return
	}
	uc.wg.Go(func() {
		path, err := uc.dialog.Pick(ctx)
		switch {
		case errors.Is(err, workstate.ErrDialogCancelled):
			ans = refuseWord(ans, workbridgev1.FolderReasonDialogCancelled)
		case err != nil:
			ans = refuseWord(ans, workbridgev1.FolderReasonDialogUnavailable)
		default:
			ans = uc.choose(ctx, ans, path, req.Mode, req.WantStack)
		}
		<-uc.dialogBusy
		uc.deliver(ctx, ans)
	})
}

// deliver gives the answer of a dialog to Core and, while Core does not take it (the link is down, Core restarted), tries
// again after a wait that doubles from the first value of [FolderRequests.WithAnswerRetry] up to its longest, until Core takes
// it or ctx ends, which is the process stopping. An answer Core drops quietly (its dialog is gone) is taken.
func (uc *FolderRequests) deliver(ctx context.Context, ans workstate.FolderAnswer) {
	wait := uc.retryFirst
	for {
		if uc.link.AnswerFolder(ctx, ans) == nil {
			return
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		wait = min(wait*2, uc.retryMax)
	}
}

// refuseFolder turns an error of a folder scenario into a refusal with its reason word. A *FolderError has its own reason; any
// other error is failed, because its text could carry a path.
func refuseFolder(ans workstate.FolderAnswer, err error) workstate.FolderAnswer {
	if fe, ok := errors.AsType[*FolderError](err); ok {
		return refuseWord(ans, fe.Reason)
	}
	return refuseWord(ans, workbridgev1.FolderReasonFailed)
}

// refuseWord answers refused with a reason word.
func refuseWord(ans workstate.FolderAnswer, reason string) workstate.FolderAnswer {
	ans.Outcome, ans.Reason = workstate.FolderRefused, reason
	ans.Listing, ans.Folder = nil, nil
	return ans
}

// okListing answers ok with a listing.
func okListing(ans workstate.FolderAnswer, l *workstate.FolderListing) workstate.FolderAnswer {
	ans.Outcome, ans.Listing = workstate.FolderOK, l
	return ans
}

// listingOf converts the listing of the browse scenario to the answer form. It always has an entry list, which is empty
// rather than absent.
func listingOf(r BrowseResult) *workstate.FolderListing {
	l := &workstate.FolderListing{Dir: r.Dir, Current: entryOf(r.Current), Prefix: r.Prefix, More: r.More, Entries: make([]workstate.FolderEntry, 0, len(r.Entries))}
	for _, e := range r.Entries {
		l.Entries = append(l.Entries, entryOf(e))
	}
	return l
}

// entryOf converts one entry of the browse scenario.
func entryOf(e BrowseEntry) workstate.FolderEntry {
	return workstate.FolderEntry{Name: e.Name, Reason: e.Reason, Repo: e.Repo, Docs: e.Docs}
}
