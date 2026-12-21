package event

import "time"

// Type names what happened to the referenced entity.
type Type string

// Event types delivered to clients.
const (
	// TypeEntityChanged reports that an entity was created or updated; the
	// client invalidates and re-fetches it.
	TypeEntityChanged Type = "entity.changed"

	// TypeEntityDeleted reports that an entity no longer exists.
	TypeEntityDeleted Type = "entity.deleted"

	// TypeNotification delivers a reference to one committed notice addressed
	// to one person; its content is fetched through GraphQL.
	TypeNotification Type = "notification"
)

// EntityKind names the family of an entity. The type is open: kinds such as
// "thread" or "message" are added as constants when a producer needs them.
type EntityKind string

// Entity kinds currently produced.
const (
	// KindUser refers to a user of the service; its Version is users.version.
	KindUser EntityKind = "user"

	// KindNotification refers to a persisted notification.
	KindNotification EntityKind = "notification"
)

// EntityRef identifies the entity an event is about.
type EntityRef struct {
	Kind EntityKind
	ID   string
}

// Event is a change notification projected for an audience. ID identifies one
// occurrence, not one frame: an execution detail and its minimal thread hint
// share ID and OccurredAt. Publishers send the detail before the hint so clients
// can process the first authorized projection and deduplicate the other by ID.
// Entity and Version describe the projection's referenced entity; a scoped hint
// may retain the thread version while its independently changing state advances.
// Payload is small and optional, never the full entity or raw execution output.
type Event struct {
	ID         string
	Type       Type
	Entity     EntityRef
	Version    int64
	OccurredAt time.Time
	Payload    map[string]any
}

// Entity kinds of the discussion slice (IMPL-005).
const (
	// KindThread refers to a thread; its Version is threads.version.
	KindThread EntityKind = "thread"

	// KindMessage refers to a message; its Version is messages.version.
	KindMessage EntityKind = "message"
)

// Entity kinds of the agents slice (IMPL-006).
const (
	// KindExecution refers to one execution of an agent; its Version is
	// executions.version and the payload names threadId, agentId, cycleId,
	// round and state so that clients can show the state without a fetch.
	KindExecution EntityKind = "execution"
)

// Entity kinds of personal peer preferences (D-108).
const (
	// KindPeerPreferences refers to the whole set of one person's mutes and
	// blocks; its ID is the owner's user ID and its Version is the list
	// version. It is published only to the owner's own streams, so their
	// other sessions refresh the set (as updatePeerBlocked in Telegram).
	KindPeerPreferences EntityKind = "peer_preferences"
)
