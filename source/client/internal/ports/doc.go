// Package ports declares the interfaces the application layer needs from the
// outside world: identity verification, persistence, event publishing, time
// and identifiers. Each interface is small and named after what it does.
// Adapters implement them and assert compatibility at compile time; tests use
// hand-written fakes.
package ports
