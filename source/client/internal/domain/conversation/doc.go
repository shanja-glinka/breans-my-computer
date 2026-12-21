// Package conversation is the Messenger domain (IMPL-044, D-72): personal and
// group conversations, members, messages with a server position and
// revision, invitations, bans, person blocks, agent tasks and the change log.
// It holds pure rules only: access, deterministic addressing, payload
// digests and opaque cursors. It never imports Core packages.
package conversation
