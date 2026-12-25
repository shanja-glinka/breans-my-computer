package telemetry

import (
	"context"
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/logging"
)

// TurnStageFields describe one stage of an agent turn, measured from the
// moment the person's message was accepted. They carry ids and bounded names
// only, never a text.
type TurnStageFields struct {
	// Surface is the screen of the turn: chat, loop, session, work or discussion.
	Surface string
	// Route is the route the turn takes, such as session or loop.
	Route string
	// Stage is the step reached, such as accepted, queued or relayed.
	Stage string
	// TaskID is the Messenger task of the turn, when there is one.
	TaskID string
	// JobID is the Orchestrator job of the turn, when there is one.
	JobID string
	// SinceAcceptMs is the time since the message was accepted, in milliseconds.
	SinceAcceptMs int64
	// TimingUnavailable omits the duration from the record and histogram.
	TimingUnavailable bool
	// Attrs are the stage's own bounded attributes, ids, codes and counts and never a text, written after the fields above.
	Attrs []slog.Attr
}

type turnStageMetrics struct {
	seconds *prometheus.HistogramVec
}

// turnStageBuckets run from a fast hand-off to a turn that takes minutes.
func turnStageBuckets() []float64 {
	return []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300}
}

func newTurnStageMetrics(r prometheus.Registerer, labels prometheus.Labels) turnStageMetrics {
	m := turnStageMetrics{seconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "threads_turn_stage_seconds", Help: "Time from the accepted message of a turn to each stage of the turn, by surface and stage.",
		ConstLabels: labels, Buckets: turnStageBuckets(),
	}, []string{"surface", "stage"})}
	r.MustRegister(m.seconds)
	return m
}

// TurnStage writes one turn_stage record to log (the process logger when log
// is nil) and observes the stage in threads_turn_stage_seconds. The record
// carries the traceId of ctx, so one trace id finds every stage of a turn. A
// nil Telemetry still writes the record and observes nothing.
func (t *Telemetry) TurnStage(ctx context.Context, log *slog.Logger, f TurnStageFields) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
		if t != nil {
			log = t.logger
		}
	}
	attrs := []slog.Attr{
		logging.Event(logging.EventTurnStage),
		slog.String("surface", f.Surface),
		slog.String("route", f.Route),
		slog.String("stage", f.Stage),
	}
	if !f.TimingUnavailable {
		attrs = append(attrs, slog.Int64("since_accept_ms", f.SinceAcceptMs))
	}
	if f.TaskID != "" {
		attrs = append(attrs, slog.String("task_id", f.TaskID))
	}
	if f.JobID != "" {
		attrs = append(attrs, slog.String("job_id", f.JobID))
	}
	attrs = append(attrs, f.Attrs...)
	log.LogAttrs(ctx, slog.LevelInfo, "turn stage", attrs...)
	if t != nil && !f.TimingUnavailable {
		t.turnStage.seconds.WithLabelValues(f.Surface, f.Stage).Observe(float64(max(f.SinceAcceptMs, 0)) / 1000)
	}
}
