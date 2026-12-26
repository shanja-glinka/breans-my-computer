package workbridgev1

import (
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/servicev1"
)

const (
	// HostServiceReadPathFormat accepts a signed read from a personal computer.
	HostServiceReadPathFormat = wire.MachinePathPrefix + "hosts/%s/work:service-read"
	// ServiceReadPath accepts the derived authority on Core's private listener.
	ServiceReadPath = wire.MachinePathPrefix + "work:service-read"
)

// ServiceReadBody binds an idempotency key and selection to the local execution attempt.
type ServiceReadBody struct {
	WorkID         string         `json:"workId"`
	ConfigRevision string         `json:"configRevision"`
	Key            string         `json:"key"`
	Args           servicev1.Args `json:"args"`
}

// Valid bounds the signed selection. Core returns change_in_chat for change attempts.
func (b *ServiceReadBody) Valid() bool {
	return b.WorkID != "" && len(b.WorkID) <= MaxIDBytes && b.ConfigRevision != "" && len(b.ConfigRevision) <= MaxRevisionBytes && b.Key != "" && len(b.Key) <= 256 && b.Args.Validate() == nil
}

// HostServiceReadRequest carries no owner or approval supplied by a computer.
type HostServiceReadRequest struct {
	wire.Header
	ServiceReadBody
}

// ServiceReadRequest adds the authority verified by Orchestrator.
type ServiceReadRequest struct {
	wire.Header
	Authority Authority       `json:"authority"`
	Body      ServiceReadBody `json:"body"`
}
