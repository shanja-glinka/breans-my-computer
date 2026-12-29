package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"

	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// PersonalRoleMCPName is the reserved, role-only MCP server name for personal Messenger turns.
const PersonalRoleMCPName = "breans_personal_role"

// PersonalRoleToolCall is one call of a tool already frozen in the task grant.
type PersonalRoleToolCall struct {
	ToolName  string
	Arguments map[string]string
}

// PersonalRoleToolResult is a bounded local command outcome returned to the model.
type PersonalRoleToolResult struct {
	Allowed      bool   `json:"allowed"`
	Code         string `json:"code,omitempty"`
	Message      string `json:"message,omitempty"`
	Output       string `json:"output,omitempty"`
	ExitCode     int    `json:"exitCode"`
	Truncated    bool   `json:"truncated,omitempty"`
	TimedOut     bool   `json:"timedOut,omitempty"`
	StopFailed   bool   `json:"stopFailed,omitempty"`
	StopUnproven bool   `json:"stopUnproven,omitempty"`
	// ImageMIMEType and ImageData are carried only as typed MCP image content. They are excluded from the legacy text JSON.
	ImageMIMEType string `json:"-"`
	ImageData     []byte `json:"-"`
}

// PersonalRoleToolServerFactory starts one attempt-scoped role-only MCP server; it offers no product or Work tools.
type PersonalRoleToolServerFactory interface {
	StartPersonalRole(context.Context, []orchv1.PersonalRoleTool, func(context.Context, PersonalRoleToolCall) (PersonalRoleToolResult, error)) (ToolSession, error)
}

// PersonalRoleCommandRunner runs one Core-validated role command through the existing no-shell executor.
type PersonalRoleCommandRunner interface {
	RunPersonalRole(context.Context, string, orchv1.PersonalRoleTool, map[string]string) (PersonalRoleToolResult, error)
}

// PersonalRoleImageOutputCommandRunner is implemented by a host that can run the explicit PNG result contract and keep it typed through MCP.
type PersonalRoleImageOutputCommandRunner interface {
	RunPersonalRoleImage(context.Context, string, orchv1.PersonalRoleTool, map[string]string) (PersonalRoleToolResult, error)
}

// PersonalRoleToolPolicy reads the existing local owner decision for the exact workrole fingerprint.
type PersonalRoleToolPolicy interface {
	PersonalRoleToolAllowed(context.Context, string, string) (bool, error)
}

// PersonalRoleToolFingerprinter delegates exact Work role fingerprint semantics to the existing role tool adapter.
type PersonalRoleToolFingerprinter interface {
	PersonalRoleToolFingerprint(orchv1.PersonalRoleTool) (string, error)
}

// PersonalRoleToolOutcomeRefused and its related values are the bounded outcomes recorded for a personal role command.
const (
	PersonalRoleToolOutcomeRefused              = "refused"
	PersonalRoleToolOutcomePolicyUnavailable    = "policy_unavailable"
	PersonalRoleToolOutcomeAuthorityUnavailable = "authority_unavailable"
	PersonalRoleToolOutcomeCancelled            = "cancelled"
	PersonalRoleToolOutcomeSucceeded            = "succeeded"
	PersonalRoleToolOutcomeFailed               = "failed"
	PersonalRoleToolOutcomeTimedOut             = "timed_out"
	PersonalRoleToolOutcomeStopUnproven         = "stop_unproven"
)

// PersonalRoleCallAudit is the durable identity of one local command invocation.
type PersonalRoleCallAudit struct {
	ID       string
	Sequence int64
}

// PersonalRoleCallJournal records intent before command launch and a bounded outcome afterward.
// Implementations must not accept arguments or output for persistence.
type PersonalRoleCallJournal interface {
	BeginPersonalRoleTool(context.Context, string, int64, string, string, string, string) (PersonalRoleCallAudit, error)
	FinishPersonalRoleTool(context.Context, string, int64, string, string) error
}

// ValidatePersonalRoleTransport checks the host-issued frozen tool list and private loopback transport before a CLI starts.
func ValidatePersonalRoleTransport(t Turn) error {
	if t.PersonalRoleMCPAddress == "" && t.PersonalRoleMCPToken == "" && len(t.PersonalRoleTools) == 0 {
		return nil
	}
	u, err := url.Parse(t.PersonalRoleMCPAddress)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/mcp" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || t.PersonalRoleMCPToken == "" || len(t.PersonalRoleTools) == 0 {
		return errors.New("personal role tools require the complete host-issued catalog and private loopback transport")
	}
	if len(t.PersonalRoleTools) > orchv1.PersonalRoleToolsMax {
		return orchv1.ErrInvalidPersonalRoleGrant
	}
	seen := make(map[string]struct{}, len(t.PersonalRoleTools))
	for _, tool := range t.PersonalRoleTools {
		if tool.Name == "" || len(tool.Name) > orchv1.PersonalRoleToolNameMax {
			return orchv1.ErrInvalidPersonalRoleGrant
		}
		if _, ok := seen[tool.Name]; ok {
			return orchv1.ErrInvalidPersonalRoleGrant
		}
		seen[tool.Name] = struct{}{}
	}
	return nil
}

// PersonalRoleToolNames returns the exact names frozen for this turn in stable order.
func PersonalRoleToolNames(tools []orchv1.PersonalRoleTool) []string {
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	return names
}

// EncodePersonalRoleToolResult creates the structured JSON value returned by the MCP role tool.
func EncodePersonalRoleToolResult(r PersonalRoleToolResult) json.RawMessage {
	raw, _ := json.Marshal(r)
	return raw
}

// PersonalRoleToolQuery binds one requested role command to the proved current host attempt.
type PersonalRoleToolQuery struct {
	HostID, AttemptID string
	Fence             int64
	ToolName          string
	Arguments         map[string]string
}

// PersonalRoleToolPermit is derived from the current assignment and its frozen task grant.
type PersonalRoleToolPermit struct {
	VariableCall *orchv1.VariableRoleCall
	Dispatch     PermitRequest
	Grant        orchv1.PersonalRoleGrant
	// FileChanges reports that the computer announced it can change the owner's files and return them (D-240).
	FileChanges bool
}

// PersonalRoleToolAuthority validates lease/fence, personal host route, and the frozen role grant.
type PersonalRoleToolAuthority interface {
	AuthorizePersonalRoleTool(context.Context, PersonalRoleToolQuery) (PersonalRoleToolPermit, error)
}

// PersonalRoleToolOrigin checks the accepted Messenger task against the current binding before each invocation.
type PersonalRoleToolOrigin interface {
	CheckPersonalRoleTool(context.Context, PersonalRoleToolPermit, string) (orchv1.PersonalRoleToolCheckResponse, error)
}

// PersonalRoleToolLink asks Orchestrator for a fresh role authorization; it never sends command data or authority identity.
type PersonalRoleToolLink interface {
	PersonalRoleTool(context.Context, string, int64, string, map[string]string) (allowed bool, reason, ownerWords string, err error)
}

// VariableRoleLink checks the exact variable command on every poll for an owner's choice.
type VariableRoleLink interface {
	ConfirmVariableRole(context.Context, orchv1.PersonalRoleToolHostRequest) (orchv1.PersonalRoleToolHostResponse, error)
}
