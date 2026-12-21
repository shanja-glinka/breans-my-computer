// Package agent holds the domain model of the agent catalogue (IMPL-006,
// decisions D-38—D-41; ownership and visibility of block E, IMPL-037): an
// agent is a persistent identity created by an operator with versioned
// behaviours (role, system prompt and character traits of package persona),
// a creator, an owner who may manage
// it and an independent enabled/visibility pair ([Access]); pools are named
// sets of agents with an owner, a visibility and a mode ([PoolAccess]); participation links an agent to one thread with a pinned
// behaviour version; a session is the stored continuation of that
// participation at the executor.
//
// The package depends only on the standard library, on the sibling package
// user for validation errors and on package persona for the character of a
// behaviour. It knows nothing about HTTP, SQL or
// the runner and reports every business outcome through sentinel errors.
package agent
