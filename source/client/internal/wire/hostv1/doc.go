// Package hostv1 is version 1 of the pull protocol between a host worker
// and Orchestrator (10-IMPLEMENTATION-DESIGN §5.4). Hosts have no inbound
// port: they register, long-poll for a DispatchEnvelope, acknowledge
// dispatching before spawning a CLI, heartbeat with their fence and send
// receipts. DTOs only.
package hostv1
