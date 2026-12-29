package loopv1

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/githubv1"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/permitv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
)

// Text reads of the assistant (IMPL-083 phase 1c §3). They cross [ReadPath] and carry only text with its sources; the rich check runs on the
// host and never crosses it.
const (
	// ToolListResources lists the resources of the owner's Breans data that the agent may read.
	ToolListResources = "list_resources"
	// ToolReadMessage reads one message of an allowed resource as text.
	ToolReadMessage = "read_message"
	// ToolReadAttachment reads the text representation of one attachment.
	ToolReadAttachment = "read_attachment"
	// ToolGitHub reads the connected account from a private chat.
	ToolGitHub = "github_read"
	// ToolRichCheck checks a reply's rich format with the host's local validator.
	ToolRichCheck = "rich_check"
)

// IsReadText reports whether name is a text read that crosses the read route (not rich_check, which stays on the host).
func IsReadText(name string) bool {
	switch name {
	case ToolListResources, ToolReadMessage, ToolReadAttachment, ToolTranscribeAudio, ToolGitHub:
		return true
	}
	return false
}

// ReadRequest is the host's selection of one text read. Orchestrator verifies
// the pinned session, turn and inputs before deriving the scope and permit itself.
type ReadRequest struct {
	wire.Header
	// SessionID is the session key the host received in [InputArgs.SessionKey].
	SessionID string `json:"sessionId"`
	// ConversationID names the conversation the session belongs to.
	ConversationID string `json:"conversationId"`
	// AgentID names the agent the session belongs to.
	AgentID string `json:"agentId"`
	// ThreadID is the provider thread the call belongs to.
	ThreadID string `json:"threadId"`
	// TurnID is the provider turn the call belongs to.
	TurnID string `json:"turnId"`
	// CommandIDs are the inputs of the turn, the first one first.
	CommandIDs []string `json:"commandIds"`
	// ActionKey is the call's key, [ActionKey] of its thread, turn and call id.
	ActionKey string `json:"actionKey"`
	// Tool is one of the text reads of this package.
	Tool string `json:"tool"`
	// Call is the toolv1 selection of the read.
	Call toolv1.Call `json:"call"`
	// GitHub contains a read-only selection without a user, host or token.
	GitHub *githubv1.Selection `json:"github,omitempty"`
	// Skill is the selection of a skill tool call (IMPL-085); nil for a text read.
	Skill *SkillSelection `json:"skill,omitempty"`
}

// Validate reports ErrInvalid unless the request names a text read with its session, turn, inputs and call.
func (r ReadRequest) Validate() error {
	c := r.Call
	if r.SessionID == "" || r.ConversationID == "" || r.AgentID == "" || r.ThreadID == "" || r.TurnID == "" || len(r.CommandIDs) == 0 ||
		slices.Contains(r.CommandIDs, "") || c.CallID == "" || r.ActionKey != ActionKey(r.ThreadID, r.TurnID, c.CallID) ||
		!IsReadText(r.Tool) && !IsSkillTool(r.Tool) || r.Tool != c.Operation || c.WorkTaskID != "" || c.WorkScopeDigest != "" || len(c.Memory) != 0 || c.RemainingBytes < 0 {
		return ErrInvalid
	}
	if r.Tool == ToolGitHub {
		if r.GitHub == nil || !r.GitHub.Valid() || r.Skill != nil || c.MessageID != "" || c.MediaID != "" || c.Revision != 0 || c.Cursor != 0 || c.Limit != 0 || c.Representation != "" || c.Recheck {
			return ErrInvalid
		}
		return nil
	}
	if r.GitHub != nil {
		return ErrInvalid
	}
	if IsSkillTool(r.Tool) {
		// A skill tool carries its own selection and none of the fields of a text read.
		if r.Skill == nil || r.Skill.Validate(r.Tool) != nil || c.MessageID != "" || c.MediaID != "" || c.Revision != 0 || c.Cursor != 0 ||
			c.Limit != 0 || c.Representation != "" || c.Recheck {
			return ErrInvalid
		}
		return nil
	}
	if r.Skill != nil {
		return ErrInvalid
	}
	if c.Representation != "" && (r.Tool != ToolReadAttachment || c.Representation != "content") {
		return ErrInvalid
	}
	return nil
}

// ScopedReadRequest is the signed Orchestrator-to-Messenger read. Messenger
// rechecks current access on every call, including replay, and uses the selected
// command's frozen scope, ACL/cutoff, source/binding and shared byte and call budgets.
type ScopedReadRequest struct {
	Host *toolv1.ToolHost `json:"host,omitempty"`
	ReadRequest
	// ScopeCommandID is the exact admitted input whose authority and frozen scope are used.
	ScopeCommandID string `json:"scopeCommandId"`
	// Permit is the dispatch identity checked by Orchestrator for the selected command.
	Permit permitv1.CheckDispatchRequest `json:"permit"`
}

// Validate checks that the signed scope selects one of the turn's commands and
// that the checked permit binds the same command and pair. Origin admission stays mandatory.
func (r ScopedReadRequest) Validate() error {
	p := r.Permit
	a := p.Authority
	if r.ReadRequest.Validate() != nil || r.ScopeCommandID == "" || !slices.Contains(r.CommandIDs, r.ScopeCommandID) ||
		p.ReservationKey == "" || p.AttemptID == "" || p.JobID == "" || p.SpecDigest == "" || p.SelectedRoute == nil ||
		a == nil || a.Origin != "messenger" || a.IntentID != r.ScopeCommandID || a.AgentID != r.AgentID || a.ContainerID != r.ConversationID {
		return ErrInvalid
	}
	return nil
}

// ValidateReadResponse rejects binary, original and host-local output before
// any result reaches the live session. Data, when present, is extracted UTF-8 text.
func ValidateReadResponse(response toolv1.Response) error {
	r := response.Result
	if r.LocalPath != "" || len(r.Memory) != 0 || (r.Representation != "" && r.Representation != "content") ||
		(len(r.Data) != 0 && (r.Representation != "content" || !strings.HasPrefix(r.MIME, "text/") || !utf8.Valid(r.Data))) {
		return ErrInvalid
	}
	return nil
}

// ToolTranscribeAudio turns a voice message or a sound file of the conversation into text (D-270). It is optional in every catalogue.
const ToolTranscribeAudio = "transcribe_audio"

// CapabilityTranscribe is announced by a program that serves transcribe_audio, by its version: a recogniser that is not ready answers the
// call with its reason. A mark that followed the recogniser would change the catalogue and start a new provider thread each time.
const CapabilityTranscribe = "assistant_loop_transcribe_v1"

// CapabilityAudioInput is announced by an executor that passes a sound file to a model that hears (Codex from 0.180.0).
const CapabilityAudioInput = "assistant_loop_audio_input_v1"
