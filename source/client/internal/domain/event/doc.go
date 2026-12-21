// Package event is the contract between the backend and connected clients
// for realtime change notification. It sits in the domain layer, depends only
// on the standard library and carries no transport or storage knowledge.
//
// Invariant: an event tells the client WHAT changed (entity kind, id and
// version) and never carries the full entity. Clients invalidate and re-fetch
// the entity through GraphQL; the version is an informational monotonic
// counter for diagnostics and future ordering, not a merge rule.
// Notifications are persisted before publication and carry only notice,
// group and message references. Their text is fetched through the same
// canonical projection that hides deleted messages.
package event
