// Package orchestration declares the ports of the Orchestrator and the host
// worker (IMPL-044 §5): durable job and attempt storage, the Core permit
// authority, the host protocol client and the provider CLI executors. The
// app packages orchestrator and hostworker consume them; orchstore,
// permitclient, hostclient and the CLI adapters implement them.
package orchestration
