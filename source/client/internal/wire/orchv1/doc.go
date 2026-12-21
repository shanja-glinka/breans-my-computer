// Package orchv1 is version 1 of the Orchestrator intake contract and of
// Orchestrator's callbacks to Messenger (10-IMPLEMENTATION-DESIGN §5.8,
// §6.2–§6.3). Core and Messenger submit, look up and cancel jobs;
// Orchestrator checks task admission with Messenger before a permit and
// pushes results to Messenger's inbox.
//
// The dedicated computer-effect callback takes a TaskResult for an ordinary
// Chat run or helper, including a terminal task. Only a supported
// ComputerEffectAck matching both grant and report revision removes its
// report from the outbox. A 404, unsupported contract version, or generic
// task-results ACK leaves the report queued for the dedicated callback.
package orchv1
