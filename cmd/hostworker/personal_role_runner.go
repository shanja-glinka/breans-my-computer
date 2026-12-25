package main

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolrun"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

var (
	_ ports.PersonalRoleCommandRunner            = personalRoleRunner{}
	_ ports.PersonalRoleImageOutputCommandRunner = personalRoleRunner{}
	_ ports.PersonalRoleToolPolicy               = personalRoleRunner{}
	_ ports.PersonalRoleCallJournal              = personalRoleRunner{}
	_ ports.PersonalRoleToolFingerprinter        = personalRoleRunner{}
	_ hostworker.ScopedRoleRunner                = personalRoleRunner{}
	_ hostworker.SkillRoleRunner                 = personalRoleRunner{}
)

type personalRoleRunner struct {
	policy  *worksqlite.PersonalRolePolicy
	journal *hostjournal.Journal
}

func (personalRoleRunner) RunPersonalRole(ctx context.Context, dir string, tool orchv1.PersonalRoleTool, values map[string]string) (ports.PersonalRoleToolResult, error) {
	if tool.ImageOutputVersion != 0 {
		return (personalRoleRunner{}).RunPersonalRoleImage(ctx, dir, tool, values)
	}
	run, err := (roletoolrun.Executor{}).RunPersonalRole(ctx, dir, tool, values)
	if err != nil {
		return ports.PersonalRoleToolResult{}, err
	}
	return ports.PersonalRoleToolResult{
		Output: run.Output, ExitCode: run.ExitCode, Truncated: run.Truncated, TimedOut: run.TimedOut,
		StopFailed: run.StopFailed, StopUnproven: run.StopUnproven,
	}, nil
}

func (personalRoleRunner) RunPersonalRoleImage(ctx context.Context, dir string, tool orchv1.PersonalRoleTool, values map[string]string) (ports.PersonalRoleToolResult, error) {
	run, err := (roletoolrun.Executor{}).RunPersonalRoleImage(ctx, dir, tool, values)
	if err != nil {
		return ports.PersonalRoleToolResult{}, err
	}
	return ports.PersonalRoleToolResult{
		Code: run.Code, Message: run.Message, Output: run.Output, ExitCode: run.ExitCode,
		Truncated: run.Truncated, TimedOut: run.TimedOut, StopFailed: run.StopFailed, StopUnproven: run.StopUnproven,
		ImageMIMEType: run.ImageMIMEType, ImageData: run.ImageData,
	}, nil
}

func (personalRoleRunner) PersonalRoleToolFingerprint(tool orchv1.PersonalRoleTool) (string, error) {
	return roletoolrun.PersonalRoleFingerprint(tool)
}

func (r personalRoleRunner) ToolDecision(ctx context.Context, ownerID, fingerprint string) (string, error) {
	if r.policy == nil {
		return "", errors.New("personal role policy is unavailable")
	}
	return r.policy.ToolDecision(ctx, ownerID, fingerprint)
}

func (r personalRoleRunner) PersonalRoleToolAllowed(ctx context.Context, ownerID, fingerprint string) (bool, error) {
	if r.policy == nil {
		return false, errors.New("personal role policy is unavailable")
	}
	return r.policy.PersonalRoleToolAllowed(ctx, ownerID, fingerprint)
}

func (r personalRoleRunner) BeginPersonalRoleTool(ctx context.Context, attemptID string, fence int64, ownerID, roleRevisionID, toolName, fingerprint string) (ports.PersonalRoleCallAudit, error) {
	if r.journal == nil {
		return ports.PersonalRoleCallAudit{}, errors.New("personal role audit journal is unavailable")
	}
	return r.journal.BeginPersonalRoleTool(ctx, attemptID, fence, ownerID, roleRevisionID, toolName, fingerprint)
}

func (r personalRoleRunner) FinishPersonalRoleTool(ctx context.Context, attemptID string, fence int64, auditID, outcome string) error {
	if r.journal == nil {
		return errors.New("personal role audit journal is unavailable")
	}
	return r.journal.FinishPersonalRoleTool(ctx, attemptID, fence, auditID, outcome)
}

// RunScopedPersonalRole runs a role call of a protected Chat or helper turn: observation only, or the navigation the owner allowed.
func (r personalRoleRunner) RunScopedPersonalRole(ctx context.Context, dir string, tool orchv1.PersonalRoleTool, values map[string]string, run hostworker.ScopedRoleRun) (ports.PersonalRoleToolResult, error) {
	if run.ObserveOnly && !hostworker.ObservationalPersonalRoleTool(tool) {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "Only observation is allowed for this task."}, nil
	}
	scope := personalupdate.DesktopRoleScope{OuterActionKey: run.ActionKey, ObserveOnly: run.ObserveOnly}
	return r.RunPersonalRole(personalupdate.WithDesktopRoleScope(ctx, scope), dir, tool, values)
}

// BindSkillCall gives a command of a skill what the server froze for its helper: the basis of a meeting command (IMPL-117) or the mark
// of an action of the personal assistant (D-223).
func (personalRoleRunner) BindSkillCall(ctx context.Context, command string, parent *orchv1.LoopParent) (bound context.Context, refusal string) {
	return roletoolrun.BindSkillCall(ctx, command, parent)
}

// RunSkillPersonalRole runs a command a skill gives a computer task's helper as Work runs a role command (IMPL-085, D-195 item 12): the
// same executor in the helper's folder, which "workcore doc" is told it may write, without the desktop scope of a protected turn.
func (personalRoleRunner) RunSkillPersonalRole(ctx context.Context, folder, turnDir string, tool orchv1.PersonalRoleTool, values map[string]string) (ports.PersonalRoleToolResult, error) {
	if tool.ImageOutputVersion != 0 {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "A command of a skill that returns an image does not run in a helper's folder."}, nil
	}
	run, err := (roletoolrun.Executor{}).RunSkillPersonalRole(ctx, folder, turnDir, tool, values)
	if err != nil {
		return ports.PersonalRoleToolResult{}, err
	}
	return ports.PersonalRoleToolResult{
		Output: run.Output, ExitCode: run.ExitCode, Truncated: run.Truncated, TimedOut: run.TimedOut,
		StopFailed: run.StopFailed, StopUnproven: run.StopUnproven,
	}, nil
}
