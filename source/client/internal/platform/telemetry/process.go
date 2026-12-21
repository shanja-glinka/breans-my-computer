package telemetry

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/logging"
)

// Process is the logger and telemetry of one service process.
type Process struct {
	// Logger is the process logger (JSON, "service", request/trace ids).
	Logger *slog.Logger
	// Telemetry observes HTTP, GraphQL and SQL of the process.
	Telemetry  *Telemetry
	log        *logging.Process
	stop       func()
	stageDrops atomic.Uint64
	stageQueue turnStageQueue
}

// Boot reads config.TelemetryConfig, builds the process logger writing to
// out at level (every record carries service, release and a processRunId
// new for this start) and the telemetry of service, serves its metrics
// until ctx ends and writes service_started. While ctx lives it writes
// log_records_dropped at most once a minute when records were lost. Close
// flushes both.
func Boot(ctx context.Context, service string, out io.Writer, level string) (*Process, error) {
	cfg, err := config.LoadTelemetry()
	if err != nil {
		return nil, err
	}
	runID, err := uuid.NewRandom()
	if err != nil {
		return nil, err
	}
	log, err := logging.NewProcess(out, logging.Options{
		Service: service, Release: cfg.Release, ProcessRunID: runID.String(), Level: level, Buffer: cfg.LogBuffer,
	})
	if err != nil {
		return nil, err
	}
	t, err := New(ctx, Settings{
		Service: service, MetricsAddr: cfg.MetricsAddr,
		SlowRequest: cfg.SlowRequest, SlowGraphQL: cfg.SlowGraphQL, SlowSQL: cfg.SlowSQL,
		AccessSample: cfg.AccessSample, GraphQLSuccessSample: cfg.GraphQLSuccessSample, OTLPEndpoint: cfg.OTLPEndpoint, TraceSample: cfg.TraceSample,
	}, log.Logger)
	if err != nil {
		return nil, err
	}
	p := &Process{Logger: log.Logger, Telemetry: t, log: log}
	t.CounterFunc("threads_log_records_dropped_total", "Log records dropped by queue or size bounds, or incomplete sink writes.", func() float64 { return float64(p.droppedLogs()) })
	stop, err := t.Start(ctx)
	if err != nil {
		return nil, err
	}
	if cfg.MetricsAddr != "" {
		log.Logger.InfoContext(ctx, "metrics listener", slog.String("address", cfg.MetricsAddr))
	}
	if cfg.OTLPEndpoint != "" {
		log.Logger.InfoContext(ctx, "tracing enabled", slog.String("endpoint", cfg.OTLPEndpoint), slog.Float64("sample", cfg.TraceSample))
	}
	log.Logger.InfoContext(ctx, "service started", logging.Event(logging.EventServiceStarted),
		slog.String("release", cfg.Release), slog.String("processRunId", runID.String()))
	p.stop = stop
	go reportDropped(ctx, log.Logger, p.droppedLogs, time.Minute)
	return p, nil
}

// DropTurnStage accounts for a record lost before it reached the process logger.
func (p *Process) DropTurnStage() { p.stageDrops.Add(1) }

func (p *Process) droppedLogs() uint64 {
	if p.log == nil {
		return p.stageDrops.Load()
	}
	return p.log.Dropped() + p.stageDrops.Load()
}

// reportDropped writes log_records_dropped each interval in which dropped
// grew. The record itself may be dropped too; the metric
// threads_log_records_dropped_total stays exact.
func reportDropped(ctx context.Context, logger *slog.Logger, dropped func() uint64, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var seen uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if now := dropped(); now > seen {
				logger.WarnContext(ctx, "log records dropped", logging.Event(logging.EventLogRecordsDropped),
					slog.Uint64("dropped", now-seen), slog.Uint64("droppedTotal", now))
				seen = now
			}
		}
	}
}

// Close exports queued spans and writes queued log records, waiting at
// most a few seconds; the metrics listener stops with Boot's context.
func (p *Process) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stages, stopStages := context.WithTimeout(ctx, time.Second)
	p.flushTurnStages(stages)
	stopStages()
	_ = p.Telemetry.Shutdown(ctx)
	p.log.Close(ctx)
}
