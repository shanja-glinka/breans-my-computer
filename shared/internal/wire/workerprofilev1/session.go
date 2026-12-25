package workerprofilev1

import (
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// WorkSessionProfilePathFormat is the host route that gives a host the worker profile document and the secret values
// its work session records (IMPL-059 B8c). It sits under the host's own path, as the other host routes do, because
// work-sessions/{verb} already belongs to the Messenger action route. The host signs the call, and the answer is no-store.
const WorkSessionProfilePathFormat = wire.MachinePathPrefix + "hosts/%s/work-sessions/%s:worker-profile"

// WorkSessionProfilePath returns the route of one work session of one host.
func WorkSessionProfilePath(hostID, sessionID string) string {
	return fmt.Sprintf(WorkSessionProfilePathFormat, hostID, sessionID)
}

// WorkSessionProfileRequest names the snapshot the host asks for. The session must record exactly this reference.
type WorkSessionProfileRequest struct {
	wire.Header
	Ref Ref `json:"ref"`
}

// WorkSessionProfileResponse is the resolved document of the snapshot and the values of the secrets it records and
// nothing else. The host keeps the values in memory only.
type WorkSessionProfileResponse struct {
	wire.Header
	Ref      Ref           `json:"ref"`
	Document Resolved      `json:"document"`
	Secrets  []SecretValue `json:"secrets"`
}

// SecretValue is one secret of a snapshot by its id and version, with its raw value; JSON carries the value as base64.
type SecretValue struct {
	ID      string `json:"id"`
	Version int64  `json:"version"`
	Value   []byte `json:"value"`
}
