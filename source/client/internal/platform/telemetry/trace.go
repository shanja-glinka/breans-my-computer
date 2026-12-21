package telemetry

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// Traceparent returns the W3C traceparent of the span in ctx, or "" when ctx
// carries no valid span. An outbox row stores it, so its consumer can
// continue the trace of the request that wrote the row.
func Traceparent(ctx context.Context) string {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return ""
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	return carrier.Get("traceparent")
}

// ContextFromTraceparent returns ctx with the remote span of traceparent as
// its parent. An empty or malformed traceparent returns ctx unchanged.
func ContextFromTraceparent(ctx context.Context, traceparent string) context.Context {
	if traceparent == "" {
		return ctx
	}
	return propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": traceparent})
}

// ContinueTraceparent returns ctx inside the trace of traceparent: ctx itself when its span already belongs to that trace, so a
// request span that continues it stays the parent, and otherwise ctx with the remote span of traceparent as its parent. An empty or
// malformed traceparent returns ctx unchanged.
func ContinueTraceparent(ctx context.Context, traceparent string) context.Context {
	remote := trace.SpanContextFromContext(ContextFromTraceparent(context.Background(), traceparent))
	if !remote.IsValid() || trace.SpanContextFromContext(ctx).TraceID() == remote.TraceID() {
		return ctx
	}
	return trace.ContextWithRemoteSpanContext(ctx, remote)
}

// StartOutboxSpan starts the span "outbox <topic>" of one delivered outbox
// row with tracer. Its parent is the trace stored in traceparent; a row
// without one starts a root span. The caller ends the span. A nil tracer
// starts a no-op span.
func StartOutboxSpan(ctx context.Context, tracer trace.Tracer, topic, traceparent string) (context.Context, trace.Span) {
	if tracer == nil {
		tracer = noop.NewTracerProvider().Tracer("")
	}
	return tracer.Start(ContextFromTraceparent(ctx, traceparent), "outbox "+topic,
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(attribute.String("messaging.destination.name", topic)))
}
