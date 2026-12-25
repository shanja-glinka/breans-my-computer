package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// AssistantMCPName is the reserved, app-owned MCP server name of the local assistant tools (IMPL-083 phase 4 L6).
const AssistantMCPName = "breans_assistant"

// The representative actions a local assistant turn may offer from its frozen manifest.
const (
	AssistantToolPreview  = "preview"
	AssistantToolSay      = "say"
	AssistantToolAsk      = "ask"
	AssistantToolSilent   = "silent"
	AssistantToolReact    = "react"
	AssistantToolDelegate = "delegate"
)

// AssistantToolNames returns a fresh copy of the representative action names in the order they are offered.
func AssistantToolNames() []string {
	return []string{AssistantToolPreview, AssistantToolSay, AssistantToolAsk, AssistantToolSilent, AssistantToolReact, AssistantToolDelegate}
}

// AssistantToolSupported reports whether a name is a representative action or the connector read.
func AssistantToolSupported(name string) bool {
	return name == workbridgev1.GitHubToolName || slices.Contains(AssistantToolNames(), name)
}

// AssistantToolCall is one call of an assistant tool as the model made it: the call id of the MCP call, the tool and its raw arguments object.
type AssistantToolCall struct {
	CallID    string
	Tool      string
	Arguments json.RawMessage
}

// AssistantToolResult is the bounded answer the model reads for one call.
type AssistantToolResult struct {
	Outcome string                         `json:"outcome"`
	Reason  string                         `json:"reason,omitempty"`
	GitHub  *workbridgev1.GitHubToolOutput `json:"github,omitempty"`
}

// AssistantToolServerFactory starts one attempt-scoped loopback MCP server that offers exactly the named tools and passes each call to call.
type AssistantToolServerFactory interface {
	StartAssistant(ctx context.Context, tools []string, call func(context.Context, AssistantToolCall) (AssistantToolResult, error)) (ToolSession, error)
}

// ValidateAssistantTransport checks the host-issued assistant tools of a turn before any CLI starts. The channel is open only to a turn that
// shares no Work skill, no personal role and no product catalogue, and names a non-empty list of distinct representative actions.
func ValidateAssistantTransport(t Turn) error {
	if t.AssistantMCPAddress == "" && t.AssistantMCPToken == "" && len(t.AssistantTools) == 0 {
		return nil
	}
	u, err := url.Parse(t.AssistantMCPAddress)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/mcp" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || t.AssistantMCPToken == "" || !validAssistantTools(t.AssistantTools) {
		return errors.New("assistant tools require the complete host-issued tool list and private loopback transport")
	}
	if t.WorkSkillMCPAddress != "" || t.WorkSkillMCPToken != "" || len(t.WorkSkillNames) != 0 ||
		t.PersonalRoleMCPAddress != "" || t.PersonalRoleMCPToken != "" || len(t.PersonalRoleTools) != 0 || (t.Tools != "" && t.Tools != "none") {
		return errors.New("assistant tools cannot share a turn with Work skills, personal role tools or the product catalogue")
	}
	return nil
}

// validAssistantTools reports whether names is a non-empty list of the representative actions, each named once.
func validAssistantTools(names []string) bool {
	if len(names) == 0 {
		return false
	}
	for i, name := range names {
		if !AssistantToolSupported(name) || slices.Contains(names[:i], name) {
			return false
		}
	}
	return true
}
