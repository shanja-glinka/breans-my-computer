package workruntime

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// RoleCommandConsent reads the current consent for a role command from Core.
type RoleCommandConsent interface {
	RoleCommand(ctx context.Context, body workbridgev1.RoleCommandBody) (workbridgev1.RoleCommandResponse, error)
}

type toolPermission string

const (
	toolTrialRefused   toolPermission = "team_trial"
	toolPermitted      toolPermission = workstate.ToolAllowed
	toolLocallyRefused toolPermission = workstate.ToolRefused
	toolForeignPending toolPermission = "foreign_pending"
	toolForeignRefused toolPermission = "foreign_refused"
	toolNoConsent      toolPermission = "consent_unavailable"
	toolOwnerMismatch  toolPermission = "owner_mismatch"
)

const foreignToolRefusal = "The owner has not enabled this command: another person wrote it. Continue without it, do not look for a way around, and say in your result what stayed unchecked."

const toolConsentUnavailable = "The owner's decision could not be checked. The command was not started."

// permit checks the local refusal first and reads live consent unless the command is already known to be trusted.
func permit(ctx context.Context, tools workstate.RoleToolStore, consent RoleCommandConsent, ownerID string, tool workstate.StoredTool) (toolPermission, error) {
	if tool.OwnerID == "" || tool.OwnerID != ownerID {
		return toolOwnerMismatch, nil
	}
	local, err := localToolPermission(ctx, tools, ownerID, tool.Digest)
	if local != toolPermitted {
		return local, err
	}
	legacy := tool.Foreign == nil
	if !legacy && !*tool.Foreign {
		return toolPermitted, nil
	}
	body := workbridgev1.RoleCommandBody{WorkID: tool.WorkID, RoleKey: tool.RoleKey, Digest: tool.Digest}
	if consent == nil || !body.Valid() {
		return toolNoConsent, nil
	}
	answer, err := consent.RoleCommand(ctx, body)
	if legacy && errors.Is(err, workstate.ErrRoleCommandRouteMissing) {
		return localToolPermission(ctx, tools, ownerID, tool.Digest)
	}
	if err != nil || !answer.Valid() {
		return toolNoConsent, nil
	}
	switch answer.Decision {
	case workbridgev1.RoleCommandPending:
		return toolForeignPending, nil
	case workbridgev1.RoleCommandRefused:
		return toolForeignRefused, nil
	}
	if legacy && !answer.Foreign {
		if err := tools.MarkRoleToolTrusted(ctx, tool.WorkID, tool.RoleKey, tool.Digest); err != nil {
			return toolNoConsent, err
		}
	}
	return localToolPermission(ctx, tools, ownerID, tool.Digest)
}

// localToolPermission reads the refusal again after a network call before allowing a launch.
func localToolPermission(ctx context.Context, tools workstate.RoleToolStore, ownerID, digest string) (toolPermission, error) {
	decision, err := tools.ToolDecision(ctx, ownerID, digest)
	if err != nil {
		return toolNoConsent, err
	}
	if decision != workstate.ToolAllowed {
		return toolLocallyRefused, nil
	}
	return toolPermitted, nil
}

// refusal describes a command that the computer did not start.
func (p toolPermission) refusal(localMessage string) (outcome, code, message string) {
	switch p {
	case toolLocallyRefused:
		return toolOutcomeRefused, workskillv1.CodeToolRefused, localMessage
	case toolForeignPending, toolForeignRefused:
		return toolOutcomeRefused, workskillv1.CodeToolRefused, foreignToolRefusal
	default:
		return toolOutcomeNotStarted, workskillv1.CodeToolUnavailable, toolConsentUnavailable
	}
}
