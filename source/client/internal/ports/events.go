package ports

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/event"
)

// EventPublisher delivers an event to the given recipients (user IDs).
// Delivery is best effort and at-most-once per call: recipients without an open
// subscription receive nothing, and the caller must not rely on delivery for
// correctness. Duplicate recipients are delivered once. Distinct calls may
// carry audience projections with the same event ID; the publisher must not
// deduplicate them globally. Sequential calls preserve delivery order, including
// calls to TopicPublisher when one adapter implements both. Implementations
// must be safe for concurrent use.
type EventPublisher interface {
	Publish(ctx context.Context, recipients []string, ev event.Event) error
}

// UserStreamCloser ends every open event stream of one user so that a
// connection opened before an admission change cannot keep receiving events
// after it. Closing a user with no open stream is a no-op; the call never
// blocks on consumers and is safe for concurrent use. Events already
// delivered to a stream's buffer are still read by the consumer before it
// observes the close, so a notification published just before the call
// reaches the person. The only caller is the blocking scenario
// (BlockUser in app/auth); the WebSocket transport reports the close to the
// client with close code 1008.
type UserStreamCloser interface {
	CloseUser(userID string)
}

// EventStreamResynchronizer recovers from a lost post-commit invalidation when
// its complete audience cannot be determined or reached. It closes existing
// subscriptions without disabling new ones, so clients reconnect and refetch
// through their normal authorized reads. It sends no entity data, never blocks
// on consumers and is safe for concurrent use.
type EventStreamResynchronizer interface {
	ResyncAll()
}
