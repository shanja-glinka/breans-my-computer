// Package orchestration holds the pure rules of the Orchestrator (IMPL-044 §5):
// the job state machine, attempt fencing, exclusive native-session binding,
// deficit round robin fairness, DAG readiness, receipts and logical operations.
// It knows neither the database nor the transport; app/orchestrator applies
// these rules inside the transactions of ports/orchestration.
package orchestration
