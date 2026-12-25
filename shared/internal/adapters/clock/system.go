package clock

import (
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
)

var _ ports.Clock = System{}

// System reports the current wall-clock time in UTC. The zero value is ready
// to use and safe for concurrent use.
type System struct{}

// NewSystem returns the wall clock.
func NewSystem() System { return System{} }

// Now returns time.Now in UTC so that stored timestamps compare uniformly.
func (System) Now() time.Time { return time.Now().UTC() }
