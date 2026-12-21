// Package notification holds the stored notice addressed to one person: what
// it says, what it points at and whether it has been read. The realtime
// projection of the same notice is [event.Notification] in package event;
// this package owns the entity that survives the delivery, so a person who
// was offline can still read it (D-59).
//
// It carries no delivery or access rules: who receives a notice is decided by
// the producing scenario, and a notice is readable only by the person named
// by UserID.
package notification
