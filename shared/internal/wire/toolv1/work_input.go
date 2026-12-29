package toolv1

import (
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// WorkHostPath accepts only current host proof for an exact automatic input.
const WorkHostPath = wire.MachinePathPrefix + "work-session-inputs:tool"

// WorkOriginPath accepts only signed Orchestrator source admission.
const WorkOriginPath = wire.MachinePathPrefix + "product-tools:read-work-input"

// WorkSelectedPath accepts only signed Messenger selected binding reads.
const WorkSelectedPath = wire.MachinePathPrefix + "product-tools:selected-work-file"

// WorkHostRequest carries input proof, never machine authority from a model.
type WorkHostRequest struct {
	wire.Header
	Query WorkQuery `json:"query"`
}

// WorkOriginRequest carries the session-derived authority to its source owner.
type WorkOriginRequest struct {
	Host *ToolHost `json:"host,omitempty"`
	wire.Header
	Authority WorkAuthority `json:"authority"`
	Call      Call          `json:"call"`
}

// WorkSelectedRequest is source-admitted Messenger byte retrieval.
type WorkSelectedRequest struct {
	Voice *VoiceAsk `json:"voice,omitempty"`
	wire.Header
	Authority      WorkAuthority `json:"authority"`
	MessageID      string        `json:"messageId"`
	BindingKey     string        `json:"bindingKey"`
	File           File          `json:"file"`
	Representation string        `json:"representation,omitempty"`
	RemainingBytes int64         `json:"remainingBytes"`
}
