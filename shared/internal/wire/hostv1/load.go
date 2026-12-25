package hostv1

import (
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// LoadPath returns the route on which a main or shared worker reports what its machine measured (D-226 item 8). An Orchestrator from before the
// route answers 404 and nothing is lost: the next report carries the present values.
func LoadPath(hostID string) string {
	return fmt.Sprintf(wire.MachinePathPrefix+"hosts/%s/load", hostID)
}

// LoadRequest is one measurement; an absent value is one the machine cannot measure. The disk is the one that holds the sessions.
type LoadRequest struct {
	wire.Header
	CPUPercent      *float64 `json:"cpuPercent,omitempty"`
	MemoryTotal     *float64 `json:"memoryTotal,omitempty"`
	MemoryAvailable *float64 `json:"memoryAvailable,omitempty"`
	DiskTotal       *float64 `json:"diskTotal,omitempty"`
	DiskAvailable   *float64 `json:"diskAvailable,omitempty"`
}

// LoadResponse acknowledges a report.
type LoadResponse struct{ wire.Header }
