// Package toolv1 defines signed per-attempt product tool delivery, never public API access.
package toolv1

import (
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/permitv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/speechv1"
)

// Machine routes use existing service-pair signers and host proof.
const (
	OriginPath   = wire.MachinePathPrefix + "product-tools:read"
	SelectedPath = wire.MachinePathPrefix + "product-tools:selected-file"
	HostPath     = wire.MachinePathPrefix + "attempts:tool"
	RouteClass   = "product-tools"
)

// OriginRequest carries an exact issued permit to its source owner.
type OriginRequest struct {
	Host *ToolHost `json:"host,omitempty"`
	wire.Header
	Permit permitv1.CheckDispatchRequest `json:"permit"`
	Call   Call                          `json:"call"`
}

// HostRequest identifies the current assignment; hosts cannot supply authority.
type HostRequest struct {
	wire.Header
	AttemptID string `json:"attemptId"`
	Fence     int64  `json:"fence"`
	Call      Call   `json:"call"`
}

// Response contains only the selected bounded product result.
type Response struct {
	wire.Header
	Result Result `json:"result"`
	// Foreign marks a message with another person's words: the host remembers that the model session has read it (D-227 item 4).
	Foreign bool `json:"foreign,omitempty"`
}

// SelectedFileRequest is Messenger-only, after origin admission and exact binding.
type SelectedFileRequest struct {
	Voice *VoiceAsk `json:"voice,omitempty"`
	wire.Header
	Permit         permitv1.CheckDispatchRequest `json:"permit"`
	MessageID      string                        `json:"messageId"`
	BindingKey     string                        `json:"bindingKey"`
	File           File                          `json:"file"`
	Representation string                        `json:"representation,omitempty"`
	RemainingBytes int64                         `json:"remainingBytes"`
}

// ToolHost is the computer of a tool call as Orchestrator proved it; neither the host nor a model can name it. Server is said explicitly:
// an empty OwnerID alone never means a server.
type ToolHost struct {
	HostID  string `json:"hostId"`
	OwnerID string `json:"ownerId,omitempty"`
	Server  bool   `json:"server,omitempty"`
}

// Valid reports a server of the platform or the computer of a person, never both and never neither.
func (h *ToolHost) Valid() bool { return h != nil && h.HostID != "" && h.Server == (h.OwnerID == "") }

// VoiceAsk begins the text of a selected voice message for one turn.
type VoiceAsk struct {
	Host *ToolHost `json:"host"`
	// MayStart tells that the message is addressed to this agent. Without it only a finished text is given.
	MayStart bool `json:"mayStart"`
}

// VoiceRead tells how the text of a sound stands for this turn. The text itself is in Data as text/plain, representation content.
type VoiceRead struct {
	State string `json:"state"` // ready, granted, working, failed, none
	// Own marks the words of the person the turn is for; absent means another person's material.
	Own          bool            `json:"own,omitempty"`
	DurationMs   int             `json:"durationMs,omitempty"`
	ProcessedMs  int             `json:"processedMs,omitempty"`
	LimitMs      int             `json:"limitMs"`
	Language     string          `json:"language,omitempty"`
	Reason       string          `json:"reason,omitempty"` // not_addressed, no_recognizer, no_speech, unreadable, recognition_failed, too_large
	RetryAfterMs int             `json:"retryAfterMs,omitempty"`
	Grant        *speechv1.Lease `json:"grant,omitempty"`
}
