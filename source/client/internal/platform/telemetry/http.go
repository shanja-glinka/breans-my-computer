package telemetry

import (
	"bufio"
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/logging"
)

// RequestIDHeader carries the request correlation id from the edge to the
// router and the owners, and back to the browser.
const RequestIDHeader = "X-Request-Id"

type httpMetrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	inFlight prometheus.Gauge
}

func newHTTPMetrics(r prometheus.Registerer, labels prometheus.Labels) httpMetrics {
	m := httpMetrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "threads_http_requests_total", Help: "HTTP requests by route pattern, method and status class.", ConstLabels: labels,
		}, []string{"route", "method", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "threads_http_request_duration_seconds", Help: "HTTP request latency by route pattern; upgraded connections are not observed.",
			ConstLabels: labels, Buckets: latencyBuckets(),
		}, []string{"route", "method"}),
		inFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "threads_http_in_flight_requests", Help: "HTTP requests being served.", ConstLabels: labels,
		}),
	}
	r.MustRegister(m.requests, m.duration, m.inFlight)
	return m
}

// HTTPOptions select the role of an HTTP listener.
type HTTPOptions struct {
	// Edge marks the public listener: it ignores a caller's request id and
	// trace context, starts its own, passes them on in the request headers
	// and returns the request id to the browser. Private listeners continue
	// what the edge (or the router) sent.
	Edge bool
	// NoRemoteParent identifies private routes where the caller must not choose the trace parent.
	NoRemoteParent func(*http.Request) bool
	// LongPolls lists route patterns that hold the request open until work
	// arrives or a timeout ends it. Their duration is waiting, not latency:
	// like a WebSocket they are counted but neither timed nor logged as
	// http_request_slow; a 5xx is still http_request_failed.
	LongPolls []string
}

// HTTP observes every request of next: a request id, a server span and a
// [RequestObservation] in the context, route metrics, and a log record when
// the request failed with 5xx (http_request_failed), was slow
// (http_request_slow), or was sampled (http_request; at debug otherwise).
// Wrap the ServeMux, so the matched route pattern labels the request.
func (t *Telemetry) HTTP(next http.Handler, opts HTTPOptions) http.Handler {
	if t == nil {
		return next
	}
	longPolls := make(map[string]bool, len(opts.LongPolls))
	for _, route := range opts.LongPolls {
		longPolls[route] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx := r.Context()
		id := r.Header.Get(RequestIDHeader)
		if opts.Edge || !validRequestID(id) {
			id = newRequestID()
			r.Header.Set(RequestIDHeader, id)
		}
		switch {
		case opts.Edge:
			w.Header().Set(RequestIDHeader, id)
			r.Header.Del("Traceparent")
			r.Header.Del("Tracestate")
		case opts.NoRemoteParent != nil && opts.NoRemoteParent(r):
			r.Header.Del("Traceparent")
			r.Header.Del("Tracestate")
			if trace.SpanContextFromContext(ctx).IsRemote() {
				ctx = trace.ContextWithSpanContext(ctx, trace.SpanContext{})
			}
		default:
			ctx = t.propagator.Extract(ctx, propagation.HeaderCarrier(r.Header))
		}
		ctx = logging.WithRequestID(ctx, id)
		ctx, _ = WithRequestObservation(ctx)
		ctx, span := t.tracer.Start(ctx, r.Method, trace.WithSpanKind(trace.SpanKindServer))
		if opts.Edge && span.SpanContext().IsValid() {
			t.propagator.Inject(ctx, propagation.HeaderCarrier(r.Header))
		}
		t.http.inFlight.Inc()
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		routed := r.WithContext(ctx)
		next.ServeHTTP(recorder, routed)
		t.http.inFlight.Dec()
		elapsed := time.Since(start)
		if recorder.status >= http.StatusInternalServerError && clientGone(routed) {
			// The caller left before the owner answered (a browser that navigated away cancels the whole chain: edge, router,
			// owner, the owner's internal calls). Nobody reads this 5xx and it is no outage: it is counted and logged as the
			// edge counts it, 499 (IMPL-077).
			recorder.status = statusClientClosedRequest
		}
		route := routed.Pattern
		if route == "" {
			route = "unmatched"
		}
		code := statusClass(recorder.status, recorder.hijacked)
		t.http.requests.WithLabelValues(route, r.Method, code).Inc()
		span.SetName(spanName(r.Method, route))
		span.SetAttributes(attribute.String("http.route", route), attribute.Int("http.response.status_code", recorder.status))
		if recorder.status >= http.StatusInternalServerError {
			span.SetStatus(codes.Error, http.StatusText(recorder.status))
		}
		span.End()
		if recorder.hijacked || recorder.status == http.StatusSwitchingProtocols {
			// A WebSocket's duration is its whole session, not a latency.
			return
		}
		if longPolls[route] {
			if recorder.status >= http.StatusInternalServerError {
				t.logRequest(routed, route, recorder.status, elapsed)
			}
			return
		}
		t.http.duration.WithLabelValues(route, r.Method).Observe(elapsed.Seconds())
		t.logRequest(routed, route, recorder.status, elapsed)
	})
}

// statusClientClosedRequest is the status of a request whose caller left before the answer (nginx's 499).
const statusClientClosedRequest = 499

// clientGone reports whether the caller of r left: its context is cancelled once the server returned from no handler yet, which
// happens only when the connection closed (or an upstream that proxied the request cancelled it).
func clientGone(r *http.Request) bool { return errors.Is(r.Context().Err(), context.Canceled) }

func (t *Telemetry) logRequest(r *http.Request, route string, status int, elapsed time.Duration) {
	level, event, message := slog.LevelDebug, logging.EventHTTPRequest, "http request"
	switch {
	case status >= http.StatusInternalServerError:
		level, event, message = slog.LevelError, logging.EventHTTPRequestFailed, "http request failed"
	case elapsed >= t.settings.SlowRequest:
		level, event, message = slog.LevelWarn, logging.EventHTTPRequestSlow, "slow http request"
	case t.settings.AccessSample > 0 && rand.Float64() < t.settings.AccessSample: //nolint:gosec // sampling, not security
		level = slog.LevelInfo
	}
	ctx := r.Context()
	if !t.logger.Enabled(ctx, level) {
		return
	}
	t.logger.LogAttrs(ctx, level, message, logging.Event(event),
		slog.String("method", r.Method), slog.String("route", route), slog.Int("statusCode", status),
		slog.Float64("durationMs", durationMs(elapsed)))
}

// spanName names a server span "METHOD route"; a pattern registered with its
// method ("GET /readyz") already carries it.
func spanName(method, route string) string {
	if strings.HasPrefix(route, method+" ") {
		return route
	}
	return method + " " + route
}

func statusClass(status int, hijacked bool) string {
	if hijacked {
		return "1xx"
	}
	return strconv.Itoa(status/100) + "xx"
}

func validRequestID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if !letter && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func newRequestID() string {
	var b [8]byte
	_, _ = crand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// statusRecorder keeps the status for metrics while passing Flush, Hijack
// and Unwrap through, so streaming, WebSocket upgrades and
// http.ResponseController keep working behind it.
type statusRecorder struct {
	http.ResponseWriter
	status   int
	wrote    bool
	hijacked bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if !s.wrote {
		s.status, s.wrote = code, true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(p []byte) (int, error) {
	s.wrote = true
	return s.ResponseWriter.Write(p)
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := s.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("telemetry: response writer does not support hijacking")
	}
	conn, rw, err := h.Hijack()
	if err == nil {
		s.hijacked = true
	}
	return conn, rw, err
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }
