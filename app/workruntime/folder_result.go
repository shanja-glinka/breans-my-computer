package workruntime

import (
	"context"
	"log/slog"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// ResultReader reads the result of a work for the site of its owner; WorkResults implements it.
type ResultReader interface {
	Changes(ctx context.Context, workID, path string) (workstate.ResultChanges, string, error)
	Shot(ctx context.Context, workID string) (workstate.ResultShot, string, error)
}

// WithResults lets the scenario answer the questions of the owner's site about the result of a work (D-224 item 5). It returns the receiver.
func (uc *FolderRequests) WithResults(r ResultReader) *FolderRequests {
	uc.results = r
	return uc
}

// resultOf answers what changed or shows the picture of the page. It changes nothing.
func (uc *FolderRequests) resultOf(ctx context.Context, ans workstate.FolderAnswer, req workstate.FolderRequest) workstate.FolderAnswer {
	if uc.results == nil {
		return refuseWord(ans, workbridgev1.FolderReasonFailed)
	}
	var (
		word string
		err  error
	)
	if req.Kind == workbridgev1.FolderKindResult {
		var changes workstate.ResultChanges
		changes, word, err = uc.results.Changes(ctx, ans.WorkID, req.Path)
		ans.Result = &changes
	} else {
		var shot workstate.ResultShot
		shot, word, err = uc.results.Shot(ctx, ans.WorkID)
		ans.Shot = &shot
	}
	if err == nil && word == "" {
		ans.Outcome = workstate.FolderOK
		return ans
	}
	ans.Result, ans.Shot = nil, nil
	if err != nil {
		if uc.log != nil {
			uc.log.WarnContext(ctx, "result of a work not read", slog.String("work", ans.WorkID), slog.Any("error", err))
		}
		word = workbridgev1.FolderReasonFailed
	}
	return refuseWord(ans, word)
}
