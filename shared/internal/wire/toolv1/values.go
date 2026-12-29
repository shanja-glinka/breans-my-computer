package toolv1

import (
	"encoding/json"
	"time"
)

// Call is a transport selection; domain validation and source admission remain mandatory.
type Call struct {
	CallID          string `json:"callId"`
	WorkTaskID      string `json:"workTaskId,omitempty"`
	WorkScopeDigest string `json:"workScopeDigest,omitempty"`
	RemainingBytes  int64  `json:"remainingBytes"`
	Operation       string `json:"operation"`
	MessageID       string `json:"messageId,omitempty"`
	Revision        int64  `json:"revision,omitempty"`
	MediaID         string `json:"mediaId,omitempty"`
	PortfolioCursor string `json:"portfolioCursor,omitempty"`
	Cursor          int    `json:"cursor,omitempty"`
	Limit           int    `json:"limit,omitempty"`
	Representation  string `json:"representation,omitempty"`
	Recheck         bool   `json:"recheck,omitempty"`
	// Memory is the operation list of a record_memory call; absent for every read, so older peers decode a read unchanged.
	Memory json.RawMessage `json:"memory,omitempty"`
}

// Source carries an exact immutable reference without granting content access.
type Source struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Digest   string `json:"digest"`
}

// File retains the canonical descriptor's existing capitalized JSON field names.
type File struct {
	ID, Name, MIME, Kind string
	SizeBytes            int64
}

// Message retains the canonical message's field order and JSON representation.
type Message struct {
	ID, ThreadID, AuthorID, AuthorKind, AuthorName, ParentID, CycleID, Text string
	Round                                                                   int
	Version                                                                 int64
	CreatedAt                                                               time.Time
	Files                                                                   []File
}

// Resource is bounded public metadata, not a used-content dependency.
type Resource struct {
	Source     Source    `json:"source"`
	Author     string    `json:"author"`
	AuthorKind string    `json:"authorKind"`
	ParentID   string    `json:"parentId,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	Files      []File    `json:"files,omitempty"`
}

// Result is selected metadata or a bounded content block, never arbitrary file access.
type Result struct {
	Voice          *VoiceRead `json:"voice,omitempty"`
	Resources      []Resource `json:"resources,omitempty"`
	NextCursor     *int       `json:"nextCursor,omitempty"`
	Truncated      bool       `json:"truncated,omitempty"`
	Source         *Source    `json:"source,omitempty"`
	Message        *Message   `json:"message,omitempty"`
	File           *File      `json:"file,omitempty"`
	Data           []byte     `json:"data,omitempty"`
	MIME           string     `json:"mime,omitempty"`
	Status         string     `json:"status,omitempty"`
	Reason         string     `json:"reason,omitempty"`
	LocalPath      string     `json:"localPath,omitempty"`
	Representation string     `json:"representation,omitempty"`
	// Memory is the outcome of a record_memory call, one element per operation.
	Memory []MemoryOutcome `json:"memory,omitempty"`
}

// MemoryOutcome transports the outcome of one memory operation: applied with its entry, or refused with a bounded code.
type MemoryOutcome struct {
	Op      string `json:"op"`
	EntryID string `json:"entryId,omitempty"`
	Applied bool   `json:"applied"`
	Reason  string `json:"reason,omitempty"`
}

// WorkScopeRef transports the source-owned automatic-input manifest reference.
type WorkScopeRef struct {
	TaskID     string    `json:"taskId"`
	Digest     string    `json:"digest"`
	Deadline   time.Time `json:"deadline"`
	InputBytes int64     `json:"inputBytes"`
}

// WorkAuthority carries derived signed authority; its domain owner revalidates it.
type WorkAuthority struct {
	ActorKind       string       `json:"actorKind,omitempty"`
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

// WorkQuery transports exact input identity; HostID is supplied by host proof.
type WorkQuery struct {
	HostID        string `json:"-"`
	SessionID     string `json:"sessionId"`
	HostCommandID string `json:"hostCommandId"`
	TaskID        string `json:"taskId"`
	NativeTurnID  string `json:"nativeTurnId"`
	ScopeDigest   string `json:"scopeDigest"`
	Call          Call   `json:"call"`
}

// Trace carries bounded delivery evidence, never resource bytes or secrets.
type Trace struct {
	Type          string `json:"type"`
	Call          Call   `json:"call"`
	ResultDigest  string `json:"resultDigest,omitempty"`
	ContentDigest string `json:"contentDigest,omitempty"`
	Bytes         int64  `json:"bytes,omitempty"`
	Cached        bool   `json:"cached,omitempty"`
	Status        string `json:"status"`
}
