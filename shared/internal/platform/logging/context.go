package logging

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel/trace"
)

// Correlation attribute keys added from the context of a record.
const (
	// RequestIDKey is the request correlation id bound by [WithRequestID].
	RequestIDKey = "requestId"
	// TraceIDKey is the trace id of the active span.
	TraceIDKey = "traceId"
	// SpanIDKey is the span id of the active span.
	SpanIDKey = "spanId"
)

type requestIDKey struct{}

// WithRequestID binds the request correlation id written as "requestId"
// on every record logged with ctx.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestID returns the correlation id bound by [WithRequestID], or "".
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// contextHandler adds requestId and, when a span is active, traceId and
// spanId, so a log record can be found from a trace and back; a record
// that names no event gets event=log. hasEvent is true when the logger was
// built With an event, and grouped once a group is open (attributes added
// after it are nested and do not name the record's event).
type contextHandler struct {
	slog.Handler
	hasEvent bool
	grouped  bool
}

func (h contextHandler) Handle(ctx context.Context, record slog.Record) error {
	if !h.hasEvent && !h.grouped && !recordHasEvent(record) {
		record.AddAttrs(Event(EventLog))
	}
	if id := RequestID(ctx); id != "" {
		record.AddAttrs(slog.String(RequestIDKey, id))
	}
	if span := trace.SpanContextFromContext(ctx); span.IsValid() {
		record.AddAttrs(slog.String(TraceIDKey, span.TraceID().String()), slog.String(SpanIDKey, span.SpanID().String()))
	}
	return h.Handler.Handle(ctx, record)
}

func recordHasEvent(record slog.Record) bool {
	found := false
	record.Attrs(func(a slog.Attr) bool {
		found = a.Key == EventKey
		return !found
	})
	return found
}

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := contextHandler{Handler: h.Handler.WithAttrs(attrs), hasEvent: h.hasEvent, grouped: h.grouped}
	if !h.grouped {
		for _, a := range attrs {
			if a.Key == EventKey {
				next.hasEvent = true
			}
		}
	}
	return next
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return contextHandler{Handler: h.Handler.WithGroup(name), hasEvent: h.hasEvent, grouped: true}
}
