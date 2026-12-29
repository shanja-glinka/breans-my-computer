package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

const fileChangeUpdateText = "Чтобы менять файлы, программе «Мой компьютер» нужно обновиться. Она сделает это сама, когда освободится. Пока пришлю исправленную копию"

type fileChangeBinder interface {
	WithFileChange(ctx context.Context, run, words string) context.Context
}

func protectedRoleProfile(env ports.Envelope) bool {
	grant := env.Payload.PersonalRole
	return env.Payload.LoopParent != nil || (grant != nil && grant.CommandScope != "")
}

// ObservationalPersonalRoleTool checks the host's independent allowlist for a read-only role call.
func ObservationalPersonalRoleTool(tool orchv1.PersonalRoleTool) bool {
	if tool.ChangesState || len(tool.Variables) > 0 {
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

// roleAuthorityFailure returns only fixed reasons because a remote error can echo tool arguments.
func roleAuthorityFailure(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, orch.ErrStaleFence):
		return string(wire.CodeStaleFence)
	}
	switch code := wire.CodeOf(err); code {
	case wire.CodeStaleFence, wire.CodeInvalidRequest, wire.CodeInvalidState, wire.CodeNotFound, wire.CodeForbidden,
		wire.CodeUnauthenticated, wire.CodeUnavailable, wire.CodeInternal, wire.CodeProviderAuthorityChanged, wire.CodePermitDenied:
		return string(code)
	}
	return "role_authority_unavailable"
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
	argv, fault := clisupport.CommandArgv(frozen.Command)
	if fault != "" {
		return ports.PersonalRoleToolResult{Code: "invalid_arguments", Message: "The frozen role command is invalid."}, nil
	}
	runner, scoped := w.cfg.PersonalRoleRunner.(ScopedRoleRunner)
	protected := protectedRoleProfile(env)
	// A command a skill gives, and one the author wrote into the role itself, runs only in a helper with a working folder, through the runner
	// Work uses (IMPL-085 review F02, D-156 item 3). The desktop commands of Breans keep the scope of a protected turn.
	skillRunner, skillRuns := w.cfg.PersonalRoleRunner.(SkillRoleRunner)
	place, inFolder := helperPlaceFrom(ctx)
	authored := len(frozen.Variables) > 0 || frozen.SkillRef != "" || protected && !clisupport.IsBreansDesktopCommand(argv)
	if authored && (env.Payload.LoopParent == nil || !env.Payload.LoopParent.Workspace || !inFolder) {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "This command runs only in the working folder of a computer task's helper, and this run has none, so it was not run. Say so in your report."}, nil
	}
	if authored && !skillRuns {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "This computer cannot run this command yet, so it was not run. Say in your report that the owner can update Breans — My Computer."}, nil
	}
	observeOnly := grant.CommandScope == orchv1.CommandScopeObserveOnly
	if observeOnly && !ObservationalPersonalRoleTool(*frozen) {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: "Only observation is allowed for this task."}, nil
	}
	variables, supportsVariables := w.cfg.PersonalRoleRunner.(VariableRoleRunner)
	if len(frozen.Variables) > 0 {
		if orchv1.SendsDemand(frozen.Command) && len(env.Payload.Attachments) > 0 {
			return ports.PersonalRoleToolResult{Code: "tool_refused", Message: privateDemandRefused}, nil
		}
		_, observed := ctx.Value(variableReadKey{}).(bool)
		if !supportsVariables || !variables.VariablesReady() || !observed || env.Payload.WorkAttempt != nil || env.Payload.WorkSession != nil {
			return ports.PersonalRoleToolResult{Code: "tool_refused", Message: variableBlocked}, nil
		}
	}
	if binder, ok := w.cfg.PersonalRoleRunner.(SkillCallBinder); ok && authored {
		bound, refusal := binder.BindSkillCall(ctx, frozen.Command, env.Payload.LoopParent)
		if refusal != "" {
			return ports.PersonalRoleToolResult{Code: "tool_refused", Message: refusal}, nil
		}
		ctx = bound
	}
	if w.Protected != nil && w.Protected.Contains([]byte(frozen.Command)) {
		return ports.PersonalRoleToolResult{Code: "tool_refused", Message: variableBlocked}, nil
	}
	for _, value := range call.Arguments {
		if w.Protected != nil && w.Protected.Contains([]byte(value)) {
			return ports.PersonalRoleToolResult{Code: "tool_refused", Message: variableBlocked}, nil
		}
	}
	var ownerWords string
	if len(frozen.Variables) == 0 {
		var allowed bool
		var reason string
		var err error
		allowed, reason, ownerWords, err = link.PersonalRoleTool(ctx, env.AttemptID, env.Fence, call.ToolName, call.Arguments)
		if err != nil {
			if w.log != nil {
				w.log.WarnContext(ctx, "personal role authority check failed", slog.String("attempt", env.AttemptID), slog.String("reason", roleAuthorityFailure(err)))
			}
			return ports.PersonalRoleToolResult{Code: "role_authority_unavailable", Message: "The current role permission could not be checked, so the command was not run."}, nil
		}
		if !allowed {
			if reason == "computer_update_required" {
				return ports.PersonalRoleToolResult{Code: reason, Message: fileChangeUpdateText}, nil
			}
			if reason == "" {
				reason = "role permission denied"
			}
			return ports.PersonalRoleToolResult{Code: "tool_refused", Message: reason}, nil
		}
	}
	changesFiles := orchv1.ChangesFiles(frozen.Command)
	fileChange, binds := w.cfg.PersonalRoleRunner.(fileChangeBinder)
	if changesFiles && (w.cfg.FileChanges == nil || !authored || !binds) {
		return ports.PersonalRoleToolResult{Code: "computer_update_required", Message: fileChangeUpdateText}, nil
	}
	if protected && !scoped && !authored {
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
	allowed, err := policy.PersonalRoleToolAllowed(ctx, authority.BudgetOwnerID, fingerprint)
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
	if len(frozen.Variables) > 0 {
		authorized := authorizeVariableRole(ctx, link, variables, env, call, auditRecord.ID)
		if authorized != nil {
			allowed, err = policy.PersonalRoleToolAllowed(authorized, authority.BudgetOwnerID, fingerprint)
		}
		if authorized == nil || err != nil || !allowed {
			_ = audit.FinishPersonalRoleTool(context.WithoutCancel(ctx), env.AttemptID, env.Fence, auditRecord.ID, ports.PersonalRoleToolOutcomeRefused)
			return ports.PersonalRoleToolResult{Code: "tool_refused", Message: variableBlocked}, nil
		}
		ctx = authorized
	}
	if changesFiles {
		ctx = fileChange.WithFileChange(ctx, env.AttemptID, ownerWords)
		defer w.cfg.FileChanges.Wake()
	}
	var result ports.PersonalRoleToolResult
	switch {
	case len(frozen.Variables) > 0:
		result = variables.RunVariableRole(ctx, env.Payload.LoopParent, place.Folder, *frozen, call.Arguments)
	case authored:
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

// authorizeVariableRole waits only for this journaled call and never accepts a legacy approval.
func authorizeVariableRole(ctx context.Context, link ports.PersonalRoleToolLink, runner VariableRoleRunner, env ports.Envelope, call ports.PersonalRoleToolCall, id string) context.Context {
	checks, ok := link.(ports.VariableRoleLink)
	foreign, observed := ctx.Value(variableReadKey{}).(bool)
	if !ok || !observed || id == "" {
		return nil
	}
	in := orchv1.PersonalRoleToolHostRequest{Header: wire.V1(), AttemptID: env.AttemptID, Fence: env.Fence, ToolName: call.ToolName, Arguments: call.Arguments, VariableCallID: id, VariablePress: foreign}
	for ctx.Err() == nil {
		eligible, press := runner.VariableRoleAccess(env.Payload.LoopParent)
		if !eligible {
			return nil
		}
		in.VariablePress = in.VariablePress || press
		out, err := checks.ConfirmVariableRole(ctx, in)
		if err != nil {
			return nil
		}
		if out.Allowed {
			switch out.Reason {
			case orchv1.VariableRoleConfirmed:
				return context.WithValue(ctx, variableApprovedKey{}, true)
			case orchv1.VariableRolePermit:
				if !in.VariablePress {
					return ctx
				}
			}
			return nil
		}
		if out.Reason != orchv1.VariableRolePending {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(2 * time.Second):
		}
	}
	return nil
}
