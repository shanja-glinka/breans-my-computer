package workbridge

import (
	"context"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

var _ workstate.FolderLink = (*Bridge)(nil)

// PollFolders fetches up to limit folder requests waiting for this host from Core (IMPL-070, D-127). The limit must be between 1
// and workbridgev1.MaxFolderRequestsPerPoll. A request that does not fit the contract is not served and fails the poll, so the
// next poll asks again.
func (b *Bridge) PollFolders(ctx context.Context, limit int) (workstate.FolderPoll, error) {
	body := workbridgev1.FolderPollBody{Limit: limit}
	if !workbridgev1.ValidFolderPoll(body) {
		return workstate.FolderPoll{}, fmt.Errorf("poll folder requests: limit %d is outside 1 to %d", limit, workbridgev1.MaxFolderRequestsPerPoll)
	}
	req := workbridgev1.HostFolderPollRequest{Header: wire.V1(), FolderPollBody: body}
	var resp workbridgev1.FolderPollResponse
	if err := b.post(ctx, workbridgev1.HostFolderRequestsPathFormat, req, &resp); err != nil {
		return workstate.FolderPoll{}, fmt.Errorf("poll folder requests: %w", err)
	}
	if len(resp.Requests) > limit {
		return workstate.FolderPoll{}, fmt.Errorf("poll folder requests: core answered %d requests for a limit of %d", len(resp.Requests), limit)
	}
	out := workstate.FolderPoll{Active: resp.Active, Requests: make([]workstate.FolderRequest, 0, len(resp.Requests))}
	for _, r := range resp.Requests {
		if !workbridgev1.ValidFolderRequest(r) {
			return workstate.FolderPoll{}, fmt.Errorf("poll folder requests: core answered a malformed request")
		}
		out.Requests = append(out.Requests, workstate.FolderRequest{
			ID: r.ID, WorkID: r.WorkID, Kind: r.Kind, Input: r.Input, Parent: r.Parent, Name: r.Name, Path: r.Path, Mode: r.Mode, Box: r.Box,
			ContinueFrom: r.ContinueFrom, StartFromCurrent: r.StartFromCurrent, WantStack: r.WantStack, Trial: r.Trial,
		})
	}
	return out, nil
}

// AnswerFolder delivers the answer to one folder request to Core. An answer that does not fit the contract is refused before any
// call; the error never names a path.
func (b *Bridge) AnswerFolder(ctx context.Context, a workstate.FolderAnswer) error {
	body := workbridgev1.FolderAnswer{ID: a.ID, WorkID: a.WorkID, Outcome: a.Outcome, Reason: a.Reason, Project: a.Project}
	if a.Listing != nil {
		l := workbridgev1.FolderListing{
			Dir: a.Listing.Dir, Current: wireEntry(a.Listing.Current), Prefix: a.Listing.Prefix, More: a.Listing.More,
			Entries: make([]workbridgev1.FolderEntry, 0, len(a.Listing.Entries)),
		}
		l.Current.Stack = workbridgev1.NormalizeFolderStack(a.Listing.Current.Stack)
		for _, e := range a.Listing.Entries {
			l.Entries = append(l.Entries, wireEntry(e))
		}
		// A note that does not fit the contract is not offered; one such note never costs the owner the listing.
		for _, n := range a.Listing.Notes {
			wn := workbridgev1.FolderNote{
				WorkID: n.WorkID, Title: n.Title, UpdatedAt: n.UpdatedAt.UTC().Format(time.RFC3339), Tasks: n.Tasks, Branch: n.Branch,
				BranchOK: n.BranchOK, Running: n.Running, ContinuedBy: n.ContinuedBy,
			}
			if workbridgev1.ValidFolderNote(wn) && len(l.Notes) < workbridgev1.MaxFolderNotes {
				l.Notes = append(l.Notes, wn)
			}
		}
		body.Listing = &l
	}
	if a.Folder != nil {
		body.Folder = &workbridgev1.FolderChoice{Name: a.Folder.Name, Mode: a.Folder.Mode, Repo: a.Folder.Repo, RepositoryKey: a.Folder.RepositoryKey, Docs: a.Folder.Docs, Stack: workbridgev1.NormalizeFolderStack(a.Folder.Stack)}
		if a.Folder.BoxBranch != "" {
			body.Folder.Box = &workbridgev1.FolderBox{Branch: a.Folder.BoxBranch}
		}
	}
	if a.Tools != nil {
		list := workbridgev1.FolderToolList{Tools: make([]workbridgev1.FolderToolState, 0, len(*a.Tools))}
		for _, t := range *a.Tools {
			list.Tools = append(list.Tools, workbridgev1.FolderToolState{Role: t.Role, Name: t.Name, ChangesState: t.ChangesState, State: t.State, Digest: t.Digest})
		}
		body.Tools = &list
	}
	if n := a.Note; n != nil {
		s := workbridgev1.FolderNoteStatus{Error: n.Error}
		if !n.WrittenAt.IsZero() {
			s.WrittenAt = n.WrittenAt.UTC().Format(time.RFC3339)
		}
		if !n.ErrorAt.IsZero() {
			s.ErrorAt = n.ErrorAt.UTC().Format(time.RFC3339)
		}
		body.Note = &s
	}
	if a.Box != nil {
		p := workbridgev1.FolderBoxPreview{Total: a.Box.Total, Terminal: a.Box.Terminal, Entries: make([]workbridgev1.FolderBoxEntry, 0, len(a.Box.Entries))}
		for _, e := range a.Box.Entries {
			p.Entries = append(p.Entries, workbridgev1.FolderBoxEntry{Name: e.Name, Bytes: e.Bytes, Dir: e.Dir, Ignored: e.Ignored})
		}
		body.Box = &p
	}
	if a.Result != nil {
		body.Result = wireResult(*a.Result)
	}
	if a.Shot != nil {
		body.Shot = &workbridgev1.ResultShot{JPEG: base64.StdEncoding.EncodeToString(a.Shot.JPEG), At: a.Shot.At.UTC().Format(time.RFC3339)}
	}
	if !workbridgev1.ValidFolderAnswer(body) {
		return fmt.Errorf("answer folder request %q: the answer does not fit the contract", a.ID)
	}
	req := workbridgev1.HostFolderAnswerRequest{Header: wire.V1(), FolderAnswer: body}
	var resp workbridgev1.FolderAnswerResponse
	if err := b.post(ctx, workbridgev1.HostFolderAnswerPathFormat, req, &resp); err != nil {
		return fmt.Errorf("answer folder request %q: %w", a.ID, err)
	}
	return nil
}

// wireEntry converts one directory of a listing to its wire form.
func wireEntry(e workstate.FolderEntry) workbridgev1.FolderEntry {
	return workbridgev1.FolderEntry{Name: e.Name, Reason: e.Reason, Repo: e.Repo, Docs: e.Docs}
}
