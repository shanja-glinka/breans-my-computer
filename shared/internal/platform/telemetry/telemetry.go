// Package telemetry gives every Go service the same metrics, traces and
// request logs for a collector (Vector → OpenObserve, see
// docs/convetions/backend/OBSERVABILITY.md):
//
//   - Prometheus metrics on a private listener: HTTP routes, GraphQL
//     operations, SQL queries by sqlc name, the database pool, the Go runtime;
//   - OpenTelemetry traces over OTLP/HTTP, continued from the caller's
//     traceparent; without an endpoint spans still carry real trace ids for
//     the logs and are exported nowhere;
//   - one record per slow or failed request, operation or query, and an
//     optional sample of fast ones, instead of a line per request; each
//     names a stable event (logging.Event*) and carries the request's
//     [RequestObservation] counters where they apply;
//   - [SummarizeGraphQLErrors], the classification of GraphQL errors into
//     expected, technical and unclassified that the edge and the owners
//     share.
//
// Labels are bounded: route patterns, operation names of the manifest, sqlc
// query names and status classes, never ids, users or texts. A nil
// *Telemetry is valid and observes nothing.
package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/logging"
)

// Settings configure [New]; cmd builds them from config.TelemetryConfig.
type Settings struct {
	// Service names the process in metrics, traces and logs.
	Service string
	// MetricsAddr is the private listener of GET /metrics; empty disables it.
	MetricsAddr string
	// SlowRequest, SlowGraphQL and SlowSQL are the warn thresholds.
	SlowRequest, SlowGraphQL, SlowSQL time.Duration
	// AccessSample is the share of fast successful requests logged at info.
	AccessSample float64
	// GraphQLSuccessSample is the share of fast owner operations without
	// errors logged as graphql_request.
	GraphQLSuccessSample float64
	// OTLPEndpoint is the OTLP/HTTP base URL; empty keeps trace ids and exports no spans.
	OTLPEndpoint string
	// TraceSample is the share of root traces recorded.
	TraceSample float64
}

// Telemetry is the observability of one process.
type Telemetry struct {
	settings   Settings
	logger     *slog.Logger
	registry   *prometheus.Registry
	provider   *sdktrace.TracerProvider
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	http       httpMetrics
	graphql    graphqlMetrics
	db         dbMetrics
	turnStage  turnStageMetrics
	stage      stageMetrics
	limited    *prometheus.CounterVec
	limitedLog logThrottle
}

// histogram buckets in seconds, from a cached read to a slow operation.
func latencyBuckets() []float64 {
	return []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}
}

// New builds the metrics registry and, with an endpoint, the trace
// exporter. It keeps its tracer provider and propagator to itself: the
// Cosmo Router in the BFF process owns the OpenTelemetry globals.
func New(ctx context.Context, s Settings, logger *slog.Logger) (*Telemetry, error) {
	if s.Service == "" {
		return nil, errors.New("telemetry: service name is required")
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	t := &Telemetry{settings: s, logger: logger, registry: prometheus.NewRegistry(), propagator: propagation.TraceContext{}}
	labels := prometheus.Labels{"service": s.Service}
	t.registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	t.http = newHTTPMetrics(t.registry, labels)
	t.graphql = newGraphQLMetrics(t.registry, labels)
	t.db = newDBMetrics(t.registry, labels)
	t.limited = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "threads_rate_limited_total", Help: "Requests refused by an edge rate limit, by policy.", ConstLabels: labels,
	}, []string{"policy"})
	t.registry.MustRegister(t.limited)
	t.turnStage = newTurnStageMetrics(t.registry, labels)
	t.stage = newStageMetrics(t.registry, labels)
	// The provider exists with or without an exporter: spans get trace ids (the
	// traceId of every log record) and the same sampling either way; only an
	// endpoint sends them anywhere.
	res := resource.NewSchemaless(attribute.String("service.name", s.Service), attribute.String("service.namespace", "threads"))
	opts := []sdktrace.TracerProviderOption{
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(s.TraceSample))),
		sdktrace.WithResource(res),
	}
	if s.OTLPEndpoint != "" {
		exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(strings.TrimRight(s.OTLPEndpoint, "/")+"/v1/traces"))
		if err != nil {
			return nil, err
		}
		opts = append(opts, sdktrace.WithBatcher(exporter))
	}
	t.provider = sdktrace.NewTracerProvider(opts...)
	t.tracer = t.provider.Tracer("github.com/shanja-glinka/agent-threads/services/main")
	return t, nil
}

// CounterFunc exposes a monotonic value read at scrape time, such as the
// dropped log records of logging.Process.
func (t *Telemetry) CounterFunc(name, help string, read func() float64) {
	if t == nil {
		return
	}
	t.registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{
		Name: name, Help: help, ConstLabels: prometheus.Labels{"service": t.settings.Service},
	}, read))
}

// RateLimited counts one refusal of an edge rate limit policy and writes a
// rate_limited record at most once a second per policy, with the refusals
// since the previous one; the client address is never logged.
func (t *Telemetry) RateLimited(ctx context.Context, policy string) {
	if t == nil {
		return
	}
	t.limited.WithLabelValues(policy).Inc()
	if refused, ok := t.limitedLog.due(policy, time.Now()); ok {
		t.logger.LogAttrs(ctx, slog.LevelInfo, "rate limit refused requests", logging.Event(logging.EventRateLimited),
			slog.String("policy", policy), slog.Int64("refused", refused))
	}
}

// maxLoggedPolicies bounds the policies whose records are throttled; the
// edge has three.
const maxLoggedPolicies = 32

// logThrottle lets one record per key through each second and counts the
// events in between.
type logThrottle struct {
	mu   sync.Mutex
	keys map[string]*throttled
}

type throttled struct {
	last    time.Time
	pending int64
}

// due counts one event of key and reports whether a record is due now,
// with the events it covers.
func (l *logThrottle) due(key string, now time.Time) (int64, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.keys == nil {
		l.keys = make(map[string]*throttled)
	}
	entry, ok := l.keys[key]
	if !ok {
		if len(l.keys) >= maxLoggedPolicies {
			return 0, false
		}
		entry = &throttled{}
		l.keys[key] = entry
	}
	entry.pending++
	if !entry.last.IsZero() && now.Sub(entry.last) < time.Second {
		return 0, false
	}
	refused := entry.pending
	entry.last, entry.pending = now, 0
	return refused, true
}

// Start serves GET /metrics and the pprof profiles under /debug/pprof/ on
// Settings.MetricsAddr (a private loopback address) until ctx ends; with no
// address it does nothing. The returned stop waits for the listener.
func (t *Telemetry) Start(ctx context.Context) (func(), error) {
	if t == nil || t.settings.MetricsAddr == "" {
		return func() {}, nil
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", t.settings.MetricsAddr)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(t.registry, promhttp.HandlerOpts{Timeout: 5 * time.Second}))
	// Profiles of the running process on the same private listener: CPU,
	// heap, goroutines, blocking and mutex contention, without a restart.
	mux.HandleFunc("GET /debug/pprof/", pprof.Index)
	mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	// A CPU profile or execution trace runs for its ?seconds; the write
	// deadline must outlast the longest one asked for (60 s).
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 75 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.logger.ErrorContext(ctx, "metrics listener stopped", slog.Any("error", err))
		}
	}()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	return func() { <-done }, nil
}

// Shutdown exports the spans still queued, waiting at most until ctx ends.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	if t == nil || t.provider == nil {
		return nil
	}
	return t.provider.Shutdown(ctx)
}

// Inject writes the trace context of ctx into an outgoing request's
// headers, so the callee continues the same trace.
func (t *Telemetry) Inject(ctx context.Context, header http.Header) {
	if t == nil {
		return
	}
	t.propagator.Inject(ctx, propagation.HeaderCarrier(header))
}

// Tracer returns the process tracer. Its spans carry trace ids always and reach
// the exporter only with an endpoint; a nil Telemetry returns a no-op tracer.
func (t *Telemetry) Tracer() trace.Tracer {
	if t == nil {
		return noop.NewTracerProvider().Tracer("")
	}
	return t.tracer
}
