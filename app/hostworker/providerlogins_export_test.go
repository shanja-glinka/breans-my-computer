package hostworker

import "context"

// ReannounceForTest pays the difference between the inventory the Orchestrator holds and the one the worker would announce now.
func (w *Worker) ReannounceForTest(ctx context.Context) { w.reannounce(ctx) }
