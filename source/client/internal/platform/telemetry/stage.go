package telemetry

import (
	"context"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/logging"
)

// Stage values of the Work and Discussion publication path (IMPL-083 phase 5 §9). They extend threads_turn_stage_seconds{surface,stage} and the
// turn_stage records; each names the step it closes.
const (
	// StageBindingResolved closes the resolution of the binding of a Work or a Discussion attempt.
	StageBindingResolved = "binding_resolved"
	// StageContextConfirmed closes the confirmation of the context of an attempt.
	StageContextConfirmed = "context_confirmed"
	// StageWorkerFenced closes the issue of a fenced handout to a host worker.
	StageWorkerFenced = "worker_fenced"
	// StageDiscussionCommitted closes the single database transition that commits the result of a Discussion attempt.
	StageDiscussionCommitted = "discussion_committed"
	// StageWorkPublished closes the capture of the oldest entry of a Work publication batch and its first request to Messenger.
	StageWorkPublished = "work_published"
	// StageWorkPublicationAcked closes the acknowledgment of a Work publication batch.
	StageWorkPublicationAcked = "work_publication_acked"
)

// Surfaces of the publication stages.
const (
	// SurfaceWork is the surface of the stages of a Work.
	SurfaceWork = "work"
	// SurfaceDiscussion is the surface of the stages of a Discussion.
	SurfaceDiscussion = "discussion"
)

// Budgets of the Work publication steps that the relay of Core measures (IMPL-083 phase 5 §9, F5-17). Core sees the capture of a batch and its
// acknowledgment only: the first request follows the capture within FirstRequestBudget (step 4 of the design table), the acknowledgment
// follows the request within AckBudget (step 5), and the capture to the acknowledgment stays within CaptureToAckBudget, their sum.
// The end-to-end budget of one Work step (1000 ms) belongs to the cross-process harness, not to Core.
const (
	// FirstRequestBudget bounds the time from the capture of the oldest entry of a batch to its first request.
	FirstRequestBudget = 150 * time.Millisecond
	// AckBudget bounds the time from the request of a batch to its acknowledgment.
	AckBudget = 250 * time.Millisecond
	// CaptureToAckBudget bounds the time from the capture of the oldest entry of a batch to its acknowledgment.
	CaptureToAckBudget = 400 * time.Millisecond
)

// Causes of a budget overshoot, the cause label of work_stage_budget_exceeded_total.
const (
	causeFirstRequest = "first_request"
	causeAck          = "ack"
	causeCaptureToAck = "capture_to_ack"
)

// publishTopic names the publication in the span of a batch.
const publishTopic = "f5.work.publication"

// StageFields describe one stage of a Work or Discussion publication path. They carry ids and bounded names only, never a text, a
// path or a secret.
type StageFields struct {
	// Surface is SurfaceWork or SurfaceDiscussion.
	Surface string
	// Route is the route the stage runs on, such as publication or cycle.
	Route string
	// Stage is one of the Stage values of this package.
	Stage string
	// WorkID is the Work of the stage; it goes to the record and the trace, never to a metric label.
	WorkID string
	// ExecutionRequestID is the execution request of the turn the stage belongs to; with WorkID it is the turn reference that a Work turn
	// stage carries as work_id and execution_request_id. It is empty when the stage has no single turn.
	ExecutionRequestID string
	// Profile is the bounded profile label of the budget metric, such as publication.
	Profile string
	// Since is the duration of the step, measured from the origin that the stage names.
	Since time.Duration
	// Chain is the duration from the capture of the oldest entry to the acknowledgment, zero when it is not measured.
	Chain time.Duration
	// TimingUnavailable omits the duration from the record and the histogram, for a stage with no known origin.
	TimingUnavailable bool
	// Attrs are the stage's own bounded attributes, such as a lane or positions, written after the fields above.
	Attrs []slog.Attr
}

type stageMetrics struct {
	exceeded *prometheus.CounterVec
	steps    prometheus.Counter
}

func newStageMetrics(r prometheus.Registerer, labels prometheus.Labels) stageMetrics {
	m := stageMetrics{
		exceeded: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "work_stage_budget_exceeded_total", Help: "Work publication steps that exceeded their budget, by stage, cause and profile.",
			ConstLabels: labels,
		}, []string{"stage", "cause", "profile"}),
		steps: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "work_step_deadline_exceeded_total", Help: "Every overshoot of a Work publication budget, across all Works.",
			ConstLabels: labels,
		}),
	}
	r.MustRegister(m.exceeded, m.steps)
	return m
}

// Stage writes one publication stage to log (the process logger when log is nil) as a turn_stage record and observes it in
// threads_turn_stage_seconds. A step that exceeds a budget also counts the overshoot in work_stage_budget_exceeded_total and
// work_step_deadline_exceeded_total, and writes a stage_budget_exceeded record with the stage, the duration, the turn reference and the trace id of ctx.
// A nil Telemetry still writes the records and observes nothing.
func (t *Telemetry) Stage(ctx context.Context, log *slog.Logger, f StageFields) {
	t.TurnStage(ctx, log, TurnStageFields{
		Surface: f.Surface, Route: f.Route, Stage: f.Stage, SinceAcceptMs: f.Since.Milliseconds(), TimingUnavailable: f.TimingUnavailable,
		Attrs: stageAttrs(f),
	})
	logger := log
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
		if t != nil {
			logger = t.logger
		}
	}
	if budget, cause, ok := stageBudget(f.Stage); ok && f.Since > budget {
		t.exceed(ctx, logger, f, cause, f.Since, budget)
	}
	if f.Chain > CaptureToAckBudget {
		t.exceed(ctx, logger, f, causeCaptureToAck, f.Chain, CaptureToAckBudget)
	}
}

// stageBudget returns the budget and the cause of a step that the relay measures from its own origin; other stages have no budget.
func stageBudget(stage string) (time.Duration, string, bool) {
	switch stage {
	case StageWorkPublished:
		return FirstRequestBudget, causeFirstRequest, true
	case StageWorkPublicationAcked:
		return AckBudget, causeAck, true
	}
	return 0, "", false
}

// exceed counts one overshoot of the budget of f.Stage and writes its stage_budget_exceeded record.
func (t *Telemetry) exceed(ctx context.Context, log *slog.Logger, f StageFields, cause string, took, budget time.Duration) {
	if t != nil {
		t.stage.exceeded.WithLabelValues(f.Stage, cause, f.Profile).Inc()
		t.stage.steps.Inc()
	}
	attrs := append([]slog.Attr{
		logging.Event(logging.EventStageBudgetExceeded), slog.String("surface", f.Surface), slog.String("stage", f.Stage),
		slog.String("cause", cause), slog.Int64("took_ms", took.Milliseconds()), slog.Int64("budget_ms", budget.Milliseconds()),
	}, stageAttrs(f)...)
	log.LogAttrs(ctx, slog.LevelWarn, "stage budget exceeded", attrs...)
}

// stageAttrs returns the attributes of a publication stage: the Work and the turn, when it has them, and the stage's own attributes.
func stageAttrs(f StageFields) []slog.Attr {
	attrs := make([]slog.Attr, 0, len(f.Attrs)+2)
	if f.WorkID != "" {
		attrs = append(attrs, slog.String("work_id", f.WorkID))
	}
	if f.ExecutionRequestID != "" {
		attrs = append(attrs, slog.String("execution_request_id", f.ExecutionRequestID))
	}
	return append(attrs, f.Attrs...)
}

// PublishSpan opens the span of one Work publication batch as a child of traceparent, the traceparent its first entry was captured
// under; an empty traceparent starts a root span. The caller ends the span. A nil Telemetry opens no span and returns ctx.
func (t *Telemetry) PublishSpan(ctx context.Context, traceparent string) (spanCtx context.Context, end func()) {
	if t == nil {
		return ctx, func() {}
	}
	spanCtx, span := t.Tracer().Start(ContextFromTraceparent(ctx, traceparent), "work publication",
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(attribute.String("messaging.destination.name", publishTopic)))
	return spanCtx, func() { span.End() }
}
