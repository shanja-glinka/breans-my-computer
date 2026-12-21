// Package hostworker is the host side of the Orchestrator pull protocol
// (IMPL-044 §5.4): register, long-poll for envelopes, verify fence, permit
// and pinned binary, ack dispatching before spawning the CLI, heartbeat,
// honour cancel and report receipts. One process runs per host; it has no
// public listener.
package hostworker
