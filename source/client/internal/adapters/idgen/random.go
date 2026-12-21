package idgen

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
)

var _ ports.IDGenerator = Random{}

// Random produces version-4 UUIDs from crypto/rand. The zero value is ready
// to use and safe for concurrent use.
type Random struct{}

// NewRandom returns the crypto/rand-backed generator.
func NewRandom() Random { return Random{} }

// NewID returns a fresh UUID or an error when the entropy source fails; it
// never panics, so a transient failure surfaces as a 500 instead of taking
// the process down.
func (Random) NewID() (string, error) {
	id, err := uuid.NewRandomFromReader(rand.Reader)
	if err != nil {
		return "", fmt.Errorf("generate uuid: %w", err)
	}
	return id.String(), nil
}

// NewWorkerID returns a shared worker identifier of the form worker-<16 lower-case
// hex digits> from crypto/rand. It satisfies the host identifier alphabet and
// cannot collide with a configured main host identifier in practice.
func (Random) NewWorkerID() (string, error) {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate worker id: %w", err)
	}
	return "worker-" + hex.EncodeToString(raw), nil
}
