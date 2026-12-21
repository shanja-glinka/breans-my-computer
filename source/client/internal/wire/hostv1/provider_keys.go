package hostv1

import (
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// ProviderKeyPathFormat is the host route that asks for the own provider key
// of a held attempt; the body is a [FenceRequest].
const ProviderKeyPathFormat = wire.MachinePathPrefix + "attempts/%s:provider-key"

// ProviderKeyPath returns the own-key route of an attempt.
func ProviderKeyPath(attemptID string) string { return fmt.Sprintf(ProviderKeyPathFormat, attemptID) }

// ProviderKeyResponse is the plaintext key for this attempt only. The host
// passes it to the provider CLI process environment and keeps no copy.
type ProviderKeyResponse struct {
	wire.Header
	Provider string `json:"provider"`
	Secret   string `json:"secret"`
}
