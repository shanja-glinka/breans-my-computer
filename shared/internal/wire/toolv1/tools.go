// Package toolv1 defines signed per-attempt product tool delivery, never public API access.
package toolv1

import (
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/permitv1"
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
	wire.Header
	Permit         permitv1.CheckDispatchRequest `json:"permit"`
	MessageID      string                        `json:"messageId"`
	BindingKey     string                        `json:"bindingKey"`
	File           File                          `json:"file"`
	Representation string                        `json:"representation,omitempty"`
	RemainingBytes int64                         `json:"remainingBytes"`
}
