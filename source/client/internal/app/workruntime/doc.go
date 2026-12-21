// Package workruntime holds the use cases of the local Work runtime (IMPL-067 B2):
// registering a work, applying owner and actor commands, scheduling attempts,
// delivering the outbox to the executor, recording the executor's reports and
// recovering after a restart.
//
// Each change of a work runs as one transaction of the workstate.Store Apply
// call: the pure transitions of package work decide it and only return outgoing
// requests, so no executor is called inside a transaction. The executor is called
// after the commit, by Deliver and Recover. An accepted request is retried with
// its execution request id, which the executor answers idempotently, so a lost
// answer never starts a second run. An unknown effect is never retried until a
// person reconciles it.
//
// Reports of the executor become transitions with command ids derived from the
// execution request and its status, so a repeated report is a receipt replay. The
// CLI and the MCP tool call the same Command instance, so they share one set of
// operations.
//
// An explicit owner-local register request may create a policy-only configuration revision with a new cooperator hourly
// cap. It preserves the complete stored team, grants, progress and attempt history. The durable request compares the
// previous revision and policy digest; scheduling waits until Core acknowledges the matching new immutable policy.
// Ordinary assembly registration cannot change service limits; its next revision inherits the latest committed policy.
package workruntime
