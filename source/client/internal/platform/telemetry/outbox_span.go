package telemetry

import "context"

// OutboxSpan opens the span of one outbox delivery as a child of traceparent and returns its end (IMPL-083 phase 0): the form the
// Messenger dispatcher and the Orchestrator relay take, so their use cases need no tracing import.
func (t *Telemetry) OutboxSpan(ctx context.Context, topic, traceparent string) (spanCtx context.Context, end func()) {
	spanCtx, span := StartOutboxSpan(ctx, t.Tracer(), topic, traceparent)
	return spanCtx, func() { span.End() }
}
