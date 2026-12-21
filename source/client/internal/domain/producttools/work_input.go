package producttools

import "time"

// MainInputKind distinguishes session ACL context from a funded chat payload.
const MainInputKind = "main_input"

// MainReadBytes bounds product reads without claiming exact native loop budgets.
const MainReadBytes int64 = 128 << 10

// WorkScopeRef binds an offered automatic input to the origin's frozen context.
type WorkScopeRef struct {
	TaskID     string    `json:"taskId"`
	Digest     string    `json:"digest"`
	Deadline   time.Time `json:"deadline"`
	InputBytes int64     `json:"inputBytes"`
}

// WorkAuthority is derived from the real session ACL and exact input record.
// NativeTurnID is a journal turn, not the NativeSessionID.
type WorkAuthority struct {
	// ActorKind is host-command-derived, never a model field.
	ActorKind       string
	ConversationID  string       `json:"conversationId"`
	TaskID          string       `json:"taskId"`
	SourceMessageID string       `json:"sourceMessageId"`
	RequesterID     string       `json:"requesterId"`
	AgentID         string       `json:"agentId"`
	SessionID       string       `json:"sessionId"`
	HostCommandID   string       `json:"hostCommandId"`
	HostID          string       `json:"hostId"`
	PrincipalID     string       `json:"principalId"`
	Executor        string       `json:"executor"`
	Profile         string       `json:"profile"`
	Workspace       string       `json:"workspace"`
	NativeSessionID string       `json:"nativeSessionId"`
	NativeTurnID    string       `json:"nativeTurnId"`
	Scope           WorkScopeRef `json:"scope"`
}

// Valid rejects incomplete source/identity bounds before origin reads.
func (a WorkAuthority) Valid() bool {
	return a.ConversationID != "" && a.TaskID != "" && a.SourceMessageID != "" && a.RequesterID != "" && a.AgentID != "" && a.SessionID != "" && a.HostCommandID != "" && a.HostID != "" && a.PrincipalID != "" && a.NativeTurnID != "" && a.NativeSessionID != "" && a.Executor != "" && a.Profile != "" && a.Scope.TaskID == a.TaskID && a.Scope.Digest != "" && !a.Scope.Deadline.IsZero() && a.Scope.InputBytes > 0 && a.Scope.InputBytes < MainReadBytes
}

// Trace records bounded delivery evidence without resource bytes or secrets.
type Trace struct {
	Type          string `json:"type"`
	Call          Call   `json:"call"`
	ResultDigest  string `json:"resultDigest,omitempty"`
	ContentDigest string `json:"contentDigest,omitempty"`
	Bytes         int64  `json:"bytes,omitempty"`
	Cached        bool   `json:"cached,omitempty"`
	Status        string `json:"status"`
}

// WorkQuery names a current automatic input under authenticated host proof.
type WorkQuery struct {
	HostID        string `json:"-"`
	SessionID     string `json:"sessionId"`
	HostCommandID string `json:"hostCommandId"`
	TaskID        string `json:"taskId"`
	NativeTurnID  string `json:"nativeTurnId"`
	ScopeDigest   string `json:"scopeDigest"`
	Call          Call   `json:"call"`
}
