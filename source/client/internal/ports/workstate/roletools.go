package workstate

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
)

// The decisions of the owner on a tool of a role, as the computer keeps them (IMPL-070 B5a, D-129 item 3). A tool is allowed
// unless the owner refused its exact command on this computer (D-137).
const (
	// ToolAllowed is the state of a tool that runs on this computer: the owner has not refused its exact command (D-137).
	ToolAllowed = "allowed"
	// ToolRefused is the decision of an owner who refused the exact command on this computer; the tool and its check do not run
	// until the owner allows it again (D-137).
	ToolRefused = "refused"
)

// StoredTool is a tool of a role of a work with the decision of the owner of the work on it.
type StoredTool struct {
	WorkID  string
	OwnerID string
	RoleKey string
	Tool    workrole.Tool
	Digest  string
	// State is [ToolAllowed] or [ToolRefused].
	State string
}

// ToolCall is one recorded call of a tool: that it was called and how it ended, never its output or arguments.
type ToolCall struct {
	WorkID, ExecutionRequestID, RoleKey, ToolName, Digest, Outcome string
	// Peer is the recipient a Telegram write names, as its grant kept it; it is empty for every other call and for a call recorded before the peer column.
	Peer       string
	CalledAtMs int64
}

// RoleToolStore keeps the tools of the roles of the works of this computer and what the owner decided on each (IMPL-070 B5a,
// D-129). The decision is by owner and exact fingerprint, never by work; only the terminal command of this
// computer writes it (D-137).
type RoleToolStore interface {
	// ReplaceRoleTools stores the tools of the roles of a work as its registration carried them, replacing what it held.
	ReplaceRoleTools(ctx context.Context, workID string, byRole map[string][]workrole.Tool) error
	// RoleTools lists the tools with their state; an empty workID lists every work and an empty roleKey every role.
	RoleTools(ctx context.Context, workID, roleKey string) ([]StoredTool, error)
	// ToolDecision returns the decision of the owner on a fingerprint: [ToolRefused] when the owner refused it, [ToolAllowed] otherwise (D-137).
	ToolDecision(ctx context.Context, ownerID, digest string) (string, error)
	// DecideTool records the decision of the owner on a fingerprint.
	DecideTool(ctx context.Context, ownerID, digest string, allow bool, atMs int64) error
	// ToolOwners returns the owners of the registered works that hold a tool with the fingerprint.
	ToolOwners(ctx context.Context, digest string) ([]string, error)
	// RecordToolCall keeps the fact of a call and its outcome.
	RecordToolCall(ctx context.Context, workID, executionRequestID, roleKey, toolName, digest, outcome string, atMs int64) error
	// RecordToolCallWithPeer keeps the fact of a call and its outcome with the recipient the call names, kept as a label of at most 256 bytes.
	RecordToolCallWithPeer(ctx context.Context, workID, executionRequestID, roleKey, toolName, digest, outcome, peer string, atMs int64) error
	// ToolCalls returns the recorded calls of a work, oldest first.
	ToolCalls(ctx context.Context, workID string) ([]ToolCall, error)
}
