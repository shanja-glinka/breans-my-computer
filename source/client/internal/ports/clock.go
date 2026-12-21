package ports

import "time"

// Clock supplies the current time so that use cases and tests agree on "now".
type Clock interface {
	Now() time.Time
}

// IDGenerator produces unique, unguessable identifiers for users, sessions
// and events. A failure of the entropy source is an infrastructure error
// that use cases propagate; it is never a business outcome. Implementations
// must be safe for concurrent use.
type IDGenerator interface {
	NewID() (string, error)
}
