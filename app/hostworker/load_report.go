package hostworker

import (
	"context"
	"log/slog"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// loadInterval is how often a worker of the platform reports the load of its machine (D-226 item 8).
const loadInterval = time.Minute

// LoadSink delivers one measurement to the Orchestrator.
type LoadSink interface {
	ReportLoad(ctx context.Context, load orch.WorkerLoad) error
}

// ReportLoad sends the measurements of read until ctx ends. A report that did not arrive is not repeated: the next one is fresher.
func ReportLoad(ctx context.Context, read func() orch.WorkerLoad, sink LoadSink, log *slog.Logger) {
	ticker := time.NewTicker(loadInterval)
	defer ticker.Stop()
	for {
		if err := sink.ReportLoad(ctx, read()); err != nil && ctx.Err() == nil {
			log.DebugContext(ctx, "worker load was not reported", slog.String("error", err.Error()))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
