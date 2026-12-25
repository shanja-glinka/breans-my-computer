package hostworker

import (
	"context"
	"errors"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

func protectedRoleProfile(env ports.Envelope) bool {
	grant := env.Payload.PersonalRole
	return env.Payload.LoopParent != nil || (grant != nil && grant.CommandScope != "")
}

// ObservationalPersonalRoleTool checks the host's independent allowlist for a read-only role call.
func ObservationalPersonalRoleTool(tool orchv1.PersonalRoleTool) bool {
	if tool.ChangesState {
		return false
	}
	argv, fault := clisupport.CommandArgv(tool.Command)
	if fault != "" {
		return false
	}
	if len(tool.Arguments) == 1 && tool.Arguments[0].Name == "window" &&
		tool.ImageOutputVersion == orchv1.PersonalRoleImageOutputVersionPNGBase64V1 {
		return clisupport.IsManagedDesktopImageRole(argv)
	}
	return len(tool.Arguments) == 0 && clisupport.IsDesktopObservationCommand(argv)
}

func (w *Worker) personalRoleCapability(env ports.Envelope, caps ports.Capabilities) string {
	grant := env.Payload.PersonalRole
	if grant == nil {
		return ""
	}
	if grant.Validate() != nil || env.Authority == nil || env.SelectedRoute == nil || env.Payload.WorkAttempt != nil || env.Payload.WorkSession != nil || len(env.Payload.WorkSkillNames) != 0 {
		return "personal_role_binding_invalid"
	}
	if env.Authority.Origin != orch.OriginMessengerTask.Scope() || env.Authority.RequesterID == "" || env.Authority.RequesterID != env.Authority.BudgetOwnerID {
		return "personal_role_binding_invalid"
	}
	// A role without tools asks nothing of this host: its instructions are already part of the frozen prompt, and no command of
	// it runs here. Only a role with tools needs the owner's own computer and the role-tool capability (D-156 item 3, IMPL-077 G9).
	if len(grant.Tools) == 0 {
		return ""
	}
	if env.Authority.PersonalHostID != w.cfg.HostID || env.Authority.PersonalWorkerGeneration < 1 ||
		env.SelectedRoute.ConnectionID != wire.PersonalConnectionPrefix+w.cfg.HostID {
		return "personal_role_binding_invalid"
	}
	if !slices.Contains(caps.Features, orch.CapabilityPersonalRoleToolsV1) {
		return "personal_role_tools_unavailable"
	}
	if !slices.Contains(caps.Features, workParticipantMCPFeature) || w.cfg.PersonalRoleTools == nil || w.cfg.PersonalRoleRunner == nil {
		return "personal_role_tools_unavailable"
	}
	if _, ok := w.cfg.PersonalRoleRunner.(ports.PersonalRoleToolPolicy); !ok {
		return "personal_role_tools_unavailable"
	}
	if _, ok := w.cfg.PersonalRoleRunner.(ports.PersonalRoleCallJournal); !ok {
		return "personal_role_tools_unavailable"
	}
	if _, ok := w.cfg.PersonalRoleRunner.(ports.PersonalRoleToolFingerprinter); !ok {
		return "personal_role_tools_unavailable"
	}
	if _, ok := w.link.(ports.PersonalRoleToolLink); !ok {
		return "personal_role_tools_unavailable"
	}
	if slices.ContainsFunc(grant.Tools, func(tool orchv1.PersonalRoleTool) bool { return tool.ImageOutputVersion != 0 }) {
		if !slices.Contains(caps.Features, orch.CapabilityPersonalRoleImageOutputV1) {
			return "personal_role_image_output_unavailable"
		}
		if _, ok := w.cfg.PersonalRoleRunner.(ports.PersonalRoleImageOutputCommandRunner); !ok {
			return "personal_role_image_output_unavailable"
		}
	}
	return ""
}

func (w *Worker) callPersonalRoleTool(ctx context.Context, cancel context.CancelCauseFunc, link ports.PersonalRoleToolLink, env ports.Envelope, dir string, call ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error) {
	grant := env.Payload.PersonalRole
	authority, route := env.Authority, env.SelectedRoute
	if grant == nil || grant.Validate() != nil || call.ToolName == "" || call.ToolName == attachment.DesktopSelectionTool || ctx.Err() != nil || authority == nil || route == nil ||
		authority.Origin != orch.OriginMessengerTask.Scope() || authority.RequesterID == "" || authority.RequesterID != authority.BudgetOwnerID ||
		authority.PersonalHostID != w.cfg.HostID || authority.PersonalWorkerGeneration < 1 || route.ConnectionID != wire.PersonalConnectionPrefix+w.cfg.HostID {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "The role tool is unavailable for this task."}, nil
	}
	var frozen *orchv1.PersonalRoleTool
	for i := range grant.Tools {
		if grant.Tools[i].Name == call.ToolName {
			frozen = &grant.Tools[i]
			break
		}
	}
	if frozen == nil || frozen.ValidateArguments(call.Arguments) != nil {
		return ports.PersonalRoleToolResult{Code: "invalid_arguments", Message: "The tool call does not match the frozen role tool."}, nil
	}
	_, fault := clisupport.CommandArgv(frozen.Command)
	if fault != "" {
		return ports.PersonalRoleToolResult{Code: "invalid_arguments", Message: "The frozen role command is invalid."}, nil
	}
	runner, scoped := w.cfg.PersonalRoleRunner.(ScopedRoleRunner)
	protected := protectedRoleProfile(env)
	// A command a skill gives runs only in a helper with a working folder, through the runner Work uses (IMPL-085 review F02).
	skillRunner, skillRuns := w.cfg.PersonalRoleRunner.(SkillRoleRunner)
	place, inFolder := helperPlaceFrom(ctx)
	fromSkill := frozen.SkillRef != ""
	if fromSkill && (env.Payload.LoopParent == nil || !env.Payload.LoopParent.Workspace || !inFolder) {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "This command of a skill runs only in the working folder of a computer task's helper, and this run has none, so it was not run. Say so in your report."}, nil
	}
	if fromSkill && !skillRuns {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "This computer cannot run the commands of a skill yet, so it was not run. Say in your report that the owner can update Breans — My Computer."}, nil
	}
	observeOnly := grant.CommandScope == orchv1.CommandScopeObserveOnly
	if observeOnly && !ObservationalPersonalRoleTool(*frozen) {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "Only observation is allowed for this task."}, nil
	}
	if binder, ok := w.cfg.PersonalRoleRunner.(SkillCallBinder); ok && fromSkill {
		bound, refusal := binder.BindSkillCall(ctx, frozen.Command, env.Payload.LoopParent)
		if refusal != "" {
			return ports.PersonalRoleToolResult{Code: "tool_refused", Message: refusal}, nil
		}
		ctx = bound
	}
	allowed, reason, err := link.PersonalRoleTool(ctx, env.AttemptID, env.Fence, call.ToolName, call.Arguments)
	if err != nil {
		return ports.PersonalRoleToolResult{Code: "role_authority_unavailable", Message: "The current role permission could not be checked, so the command was not run."}, nil
	}
	if !allowed {
		if reason == "" {
			reason = "role permission denied"
		}
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: reason}, nil
	}
	if protected && !scoped && !fromSkill {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "The protected role runner is unavailable."}, nil
	}
	policy, policyOK := w.cfg.PersonalRoleRunner.(ports.PersonalRoleToolPolicy)
	audit, auditOK := w.cfg.PersonalRoleRunner.(ports.PersonalRoleCallJournal)
	fingerprinter, fingerprintOK := w.cfg.PersonalRoleRunner.(ports.PersonalRoleToolFingerprinter)
	if !policyOK || !auditOK || !fingerprintOK {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "The local role permission and audit store are unavailable, so the command was not run."}, nil
	}
	fingerprint, err := fingerprinter.PersonalRoleToolFingerprint(*frozen)
	if err != nil || fingerprint == "" {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "The frozen role command has no valid local fingerprint, so it was not run."}, nil
	}
	auditRecord, err := audit.BeginPersonalRoleTool(ctx, env.AttemptID, env.Fence, authority.BudgetOwnerID, grant.RoleRevisionID, frozen.Name, fingerprint)
	if err != nil {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "The local role audit could not be written, so the command was not run."}, nil
	}
	allowed, err = policy.PersonalRoleToolAllowed(ctx, authority.BudgetOwnerID, fingerprint)
	if err != nil {
		_ = audit.FinishPersonalRoleTool(context.WithoutCancel(ctx), env.AttemptID, env.Fence, auditRecord.ID, ports.PersonalRoleToolOutcomePolicyUnavailable)
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "The local role permission could not be checked, so the command was not run."}, nil
	}
	if !allowed {
		_ = audit.FinishPersonalRoleTool(context.WithoutCancel(ctx), env.AttemptID, env.Fence, auditRecord.ID, ports.PersonalRoleToolOutcomeRefused)
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "The owner refused this exact role command on this computer."}, nil
	}
	if err := ctx.Err(); err != nil {
		_ = audit.FinishPersonalRoleTool(context.WithoutCancel(ctx), env.AttemptID, env.Fence, auditRecord.ID, ports.PersonalRoleToolOutcomeCancelled)
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "The task was cancelled before the command started."}, nil
	}
	var result ports.PersonalRoleToolResult
	switch {
	case fromSkill:
		result, err = skillRunner.RunSkillPersonalRole(ctx, place.Folder, place.TurnDir, *frozen, call.Arguments)
	case protected:
		scope := ScopedRoleRun{ObserveOnly: observeOnly}
		if env.Payload.LoopParent != nil {
			scope.ActionKey = env.Payload.LoopParent.ActionKey
		}
		result, err = runner.RunScopedPersonalRole(ctx, dir, *frozen, call.Arguments, scope)
	default:
		result, err = w.cfg.PersonalRoleRunner.RunPersonalRole(ctx, dir, *frozen, call.Arguments)
	}
	if err != nil {
		if cancel != nil {
			cancel(errors.New("personal role command outcome is unknown"))
		}
		return ports.PersonalRoleToolResult{Allowed: true, Code: "tool_execution_unknown", Message: "The command may have run; inspect its effect before trying again."}, nil
	}
	result.Allowed = true
	outcome := ports.PersonalRoleToolOutcomeSucceeded
	if result.ExitCode != 0 || result.Code != "" {
		outcome = ports.PersonalRoleToolOutcomeFailed
	}
	if result.StopFailed || result.StopUnproven {
		if cancel != nil {
			cancel(errors.New("personal role command stop was not proven"))
		}
		result.Code = "tool_execution_unknown"
		result.Message = "The command may still be running or may have changed state; stop was not proven, so this turn is ending."
		outcome = ports.PersonalRoleToolOutcomeStopUnproven
	} else if result.TimedOut {
		result.Code = "tool_timed_out"
		result.Message = "The command timed out. Check its effect before retrying."
		outcome = ports.PersonalRoleToolOutcomeTimedOut
	}
	if err := audit.FinishPersonalRoleTool(context.WithoutCancel(ctx), env.AttemptID, env.Fence, auditRecord.ID, outcome); err != nil {
		if cancel != nil {
			cancel(errors.New("personal role command audit outcome is unknown"))
		}
		return ports.PersonalRoleToolResult{Allowed: true, Code: "tool_execution_unknown", Message: "The command may have run; its result was not durably recorded, so this turn is ending."}, nil
	}
	return result, nil
}
