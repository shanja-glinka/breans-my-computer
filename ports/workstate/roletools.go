package workstate

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
)

// ErrRoleCommandRouteMissing reports a server version without the command consent route.
var ErrRoleCommandRouteMissing = errors.New("role command consent route is missing")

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
	// Foreign reports whether Core requires live consent. Nil marks a row stored before provenance was recorded.
	Foreign *bool
	// State is [ToolAllowed] or [ToolRefused].
	State string
}

// RoleToolKey identifies a command within the tools of one Work registration that is not simply trusted: it was written by another person, or,
// with Unclassified, the server said nothing about its author (an older one never does), so consent is asked before it runs.
type RoleToolKey struct {
	RoleKey, Name string
	Unclassified  bool
}

// WorkRevision names a work and the assembly revision it runs on.
type WorkRevision struct{ WorkID, Revision string }

// ToolCall is one recorded call of a tool: that it was called and how it ended, never its output or arguments. A call is written before its program
// starts, with the outcome [ToolStarted].
type ToolCall struct {
	WorkID, ExecutionRequestID, RoleKey, ToolName, Digest, Outcome string
	// InvocationDigest identifies the exact command and its argument values without keeping the values.
	InvocationDigest string
	// Peer is the recipient a Telegram write names, as its grant kept it; it is empty for every other call and for a call recorded before the peer column.
	Peer       string
	CalledAtMs int64
	// External says the call may have changed something outside the copy of the Work (D-245).
	External bool
}

// RoleToolStore keeps the tools of the roles of the works of this computer and what the owner decided on each (IMPL-070 B5a,
// D-129). The decision is by owner and exact fingerprint, never by work; only the terminal command of this
// computer writes it (D-137).
type RoleToolStore interface {
	// ReplaceRoleTools replaces the Work's tools and marks commands that require live consent, including unchanged commands already marked foreign.
	// A command that is not among marks is trusted.
	ReplaceRoleTools(ctx context.Context, workID string, byRole map[string][]workrole.Tool, marks ...RoleToolKey) error
	// MarkRoleToolTrusted records Core's classification for a legacy row with the exact fingerprint.
	MarkRoleToolTrusted(ctx context.Context, workID, roleKey, digest string) error
	// SetRoleToolsStale keeps whether the tools of the work were stored without Core saying who wrote them: the commands of other people may then be
	// missing. StaleRoleTools returns such works, or only the one named, with the assembly revision each runs on.
	SetRoleToolsStale(ctx context.Context, workID string, stale bool) error
	StaleRoleTools(ctx context.Context, workID string) ([]WorkRevision, error)
	// RoleTools lists the tools with their state; an empty workID lists every work and an empty roleKey every role.
	RoleTools(ctx context.Context, workID, roleKey string) ([]StoredTool, error)
	// ToolDecision returns the decision of the owner on a fingerprint: [ToolRefused] when the owner refused it, [ToolAllowed] otherwise (D-137).
	ToolDecision(ctx context.Context, ownerID, digest string) (string, error)
	// DecideTool records the decision of the owner on a fingerprint.
	DecideTool(ctx context.Context, ownerID, digest string, allow bool, atMs int64) error
	// ToolOwners returns the owners of the registered works that hold a tool with the fingerprint.
	ToolOwners(ctx context.Context, digest string) ([]string, error)
	// RecordToolCall keeps the fact and the outcome of a call that changed nothing outside: a refusal, a check, an action of this program.
	RecordToolCall(ctx context.Context, workID, executionRequestID, roleKey, toolName, digest, outcome string, atMs int64) error
	// BeginToolCall keeps a call before its program starts and returns its number. Without it the program must not start. The peer is kept as a label of
	// at most 256 bytes.
	BeginToolCall(ctx context.Context, call ToolCall) (id int64, err error)
	// EndToolCall writes the outcome of a call that was begun.
	EndToolCall(ctx context.Context, id int64, outcome string) error
	// ToolCalls returns the recorded calls of a work, oldest first.
	ToolCalls(ctx context.Context, workID string) ([]ToolCall, error)
}
