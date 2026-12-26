package workruntime

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// AssistantGitHubScope reads the Work state while the local attempt's exact input set and turn are still current.
type AssistantGitHubScope interface {
	ReadAssistantGitHubScope(ctx context.Context, req workconvv1.ActRequest) (work.State, bool, error)
}

func (uc *AssistantAct) assistantGitHubRead(ctx context.Context, req workconvv1.ActRequest) (workconvv1.ActReceipt, error) {
	digest, err := workleasev1.DigestOf(req)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	denied := func(reason string) (workconvv1.ActReceipt, error) {
		return assistantDenied(req, digest, "denied", reason), nil
	}
	selection, ok := workbridgev1.DecodeGitHubSelection(req.Arguments)
	if !ok || req.Reaction != nil || req.Preview != nil {
		return denied("invalid_arguments")
	}
	scope, ok := uc.attempts.(AssistantGitHubScope)
	if !ok || uc.github == nil {
		return denied("github_unavailable")
	}
	state, allowed, err := scope.ReadAssistantGitHubScope(ctx, req)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	if state.Trial.Active() {
		return denied(work.TrialRefusal)
	}
	if !allowed || !ownerGitHubAssignment(state, req) {
		return denied("private_owner_assignment_required")
	}
	text, err := uc.github.ReadGitHub(ctx, workbridgev1.GitHubReadBody{
		WorkID: state.Work.ID, ConfigRevision: state.Work.ConfigRevision, Selection: selection,
	})
	if err != nil {
		return denied("github_unavailable_for_this_work")
	}
	now, allowed, err := scope.ReadAssistantGitHubScope(ctx, req)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	if !allowed || state.Work.ConfigRevision != now.Work.ConfigRevision || !ownerGitHubAssignment(now, req) {
		return denied("attempt_changed_during_github_read")
	}
	text, truncated := capToolOutput(text, false)
	result := assistantDenied(req, digest, "applied", "")
	result.GitHub = &workbridgev1.GitHubToolOutput{Text: text, Truncated: truncated}
	return result, nil
}

func ownerGitHubAssignment(state work.State, req workconvv1.ActRequest) bool {
	if state.Work.ID != req.Scope.WorkID || state.Work.OwnerID != req.Scope.OwnerID || state.ExecutionStopped(req.ItemID) {
		return false
	}
	_, ok := ownerAssignmentSource(state, req.ItemID)
	return ok
}
