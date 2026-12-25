package workruntime

import (
	"context"
	"strconv"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/githubv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// GitHubReader reads a selection through the computer's signed bridge to Core.
type GitHubReader interface {
	ReadGitHub(context.Context, workbridgev1.GitHubReadBody) (string, error)
}

// WithGitHub enables the built-in Work connector when a signed bridge exists.
func (uc *RoleToolCalls) WithGitHub(github GitHubReader) *RoleToolCalls {
	uc.github = github
	return uc
}

func (uc *RoleToolCalls) githubRead(ctx context.Context, state work.State, binding workskillv1.Binding, at attemptRole, call workskillv1.ToolCall) (workskillv1.ToolResponse, error) {
	var out workskillv1.ToolResponse
	selection, ok := githubSelection(call.Arguments)
	if !ok {
		return refuseTool(out, workskillv1.CodeToolArguments, "select a GitHub read with op and its supported arguments"), nil
	}
	reader, ok := uc.store.(workstate.SkillSessionReader)
	if !ok || uc.github == nil {
		return refuseTool(out, workskillv1.CodeToolUnavailable, "this computer's GitHub connection is unavailable"), nil
	}
	if _, ok := ownerAssignmentSource(state, at.ItemID); !ok {
		return refuseTool(out, workskillv1.CodeToolRefused, "GitHub reads require the owner's assignment in their private Work"), nil
	}
	text, err := uc.github.ReadGitHub(ctx, workbridgev1.GitHubReadBody{
		WorkID: state.Work.ID, ConfigRevision: state.Work.ConfigRevision, Selection: selection,
	})
	if err != nil {
		return refuseTool(out, workskillv1.CodeToolUnavailable, "GitHub could not read this selection for the current private Work and its computer"), nil
	}
	// A stop, a stale attempt or a replacement of the binding during the read must also withhold the data.
	now, session, err := reader.ReadSkillSession(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID)
	if err != nil {
		return workskillv1.ToolResponse{}, err
	}
	meta, err := decodeSkillMetadata(session.Data)
	if err != nil {
		return workskillv1.ToolResponse{}, err
	}
	attempt, _, validationErr := validateNativeAttempt(now, binding, false)
	if meta.Binding != binding || !meta.Native || meta.Closed || validationErr != nil ||
		now.Work.ConfigRevision != state.Work.ConfigRevision || !meta.matchesProject(now, attempt.ItemID) ||
		now.ProjectNoticeAttempt(attempt.ExecutionRequestID) {
		return refuseTool(out, workskillv1.CodeToolRefused, "the Work attempt ended or changed during the GitHub read"), nil
	}
	if _, ok := ownerAssignmentSource(now, attempt.ItemID); !ok {
		return refuseTool(out, workskillv1.CodeToolRefused, "the owner's assignment changed during the GitHub read"), nil
	}
	if err := uc.tools.RecordToolCall(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID, at.Role,
		workbridgev1.GitHubToolName, workbridgev1.GitHubToolName, toolOutcomeOK, uc.clock.Now().UnixMilli()); err != nil {
		return workskillv1.ToolResponse{}, err
	}
	text, truncated := capToolOutput(text, false)
	out.Status, out.Effect = workskillv1.StatusApplied, workskillv1.EffectNone
	out.Data = workskillv1.ToolOutcome{Output: text, Truncated: truncated}.Encode()
	return out, nil
}

func githubSelection(args map[string]string) (githubv1.Selection, bool) {
	var s githubv1.Selection
	for name, value := range args {
		switch name {
		case "op":
			s.Op = value
		case "owner":
			s.Owner = value
		case "repo":
			s.Repo = value
		case "path":
			s.Path = value
		case "ref":
			s.Ref = value
		case "page", "number":
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 {
				return githubv1.Selection{}, false
			}
			if name == "page" {
				s.Page = n
			} else {
				s.Number = n
			}
		default:
			return githubv1.Selection{}, false
		}
	}
	return s, s.Valid()
}
