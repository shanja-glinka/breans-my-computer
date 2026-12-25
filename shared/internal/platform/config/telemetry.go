package config

import (
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/caarlos0/env/v11"
)

// TelemetryConfig is read by every long-running Go service (bff, core,
// messenger, orchestrator, hostworker): logs, metrics and traces for a
// collector such as Vector (docs/convetions/backend/OBSERVABILITY.md).
// Everything that costs per request is off or sampled by default.
type TelemetryConfig struct {
	// MetricsAddr is METRICS_ADDR, the private host:port of GET /metrics in
	// the Prometheus text format; empty disables the listener.
	MetricsAddr string `env:"METRICS_ADDR"`
	// LogBuffer is LOG_BUFFER, log records that may wait for the background
	// writer; default 8192. 0 writes synchronously (tests, diagnostics).
	LogBuffer int `env:"LOG_BUFFER" envDefault:"8192"`
	// SlowRequest is LOG_SLOW_REQUEST; an HTTP request at least this long is
	// logged at warn; default 1s.
	SlowRequest time.Duration `env:"LOG_SLOW_REQUEST" envDefault:"1s"`
	// SlowGraphQL is LOG_SLOW_GRAPHQL; a GraphQL operation at least this long
	// is logged at warn; default 500ms.
	SlowGraphQL time.Duration `env:"LOG_SLOW_GRAPHQL" envDefault:"500ms"`
	// SlowSQL is LOG_SLOW_SQL; a query at least this long is logged at warn
	// with its sqlc name, never its arguments; default 200ms.
	SlowSQL time.Duration `env:"LOG_SLOW_SQL" envDefault:"200ms"`
	// GraphQLSuccessSample is LOG_GRAPHQL_SUCCESS_SAMPLE, the share 0…1 of
	// fast owner GraphQL operations without errors also logged as
	// graphql_request; default 0.
	GraphQLSuccessSample float64 `env:"LOG_GRAPHQL_SUCCESS_SAMPLE" envDefault:"0"`
	// Release is APP_RELEASE, the deployed commit (short SHA) written as
	// "release" on every log record; empty locally. At most 64 letters,
	// digits, '.', '_' and '-'.
	Release string `env:"APP_RELEASE"`
	// AccessSample is LOG_ACCESS_SAMPLE, the share 0…1 of fast successful
	// requests also logged at info; default 0 (metrics count them).
	AccessSample float64 `env:"LOG_ACCESS_SAMPLE" envDefault:"0"`
	// OTLPEndpoint is OTEL_EXPORTER_OTLP_ENDPOINT, the OTLP/HTTP base URL of
	// the trace collector (e.g. http://127.0.0.1:4318); empty disables
	// tracing at zero cost.
	OTLPEndpoint string `env:"OTEL_EXPORTER_OTLP_ENDPOINT"`
	// TraceSample is OTEL_TRACES_SAMPLER_ARG, the share 0…1 of root traces
	// recorded; a caller's sampled parent is always followed; default 0.05.
	TraceSample float64 `env:"OTEL_TRACES_SAMPLER_ARG" envDefault:"0.05"`
}

// LoadTelemetry reads and validates [TelemetryConfig].
func LoadTelemetry() (TelemetryConfig, error) {
	var cfg TelemetryConfig
	if err := env.Parse(&cfg); err != nil {
		return TelemetryConfig{}, fmt.Errorf("parse environment: %w", err)
	}
	if cfg.LogBuffer < 0 || cfg.SlowRequest <= 0 || cfg.SlowGraphQL <= 0 || cfg.SlowSQL <= 0 {
		return TelemetryConfig{}, errors.New("LOG_BUFFER must not be negative and LOG_SLOW_* must be positive")
	}
	for _, share := range []float64{cfg.AccessSample, cfg.GraphQLSuccessSample, cfg.TraceSample} {
		if share < 0 || share > 1 {
			return TelemetryConfig{}, errors.New("LOG_ACCESS_SAMPLE, LOG_GRAPHQL_SUCCESS_SAMPLE and OTEL_TRACES_SAMPLER_ARG must be within 0…1")
		}
	}
	if !validRelease(cfg.Release) {
		return TelemetryConfig{}, errors.New("APP_RELEASE must be at most 64 letters, digits, '.', '_' or '-'")
	}
	if cfg.MetricsAddr != "" {
		if _, _, err := net.SplitHostPort(cfg.MetricsAddr); err != nil {
			return TelemetryConfig{}, fmt.Errorf("METRICS_ADDR: %w", err)
		}
	}
	if err := absoluteURL("OTEL_EXPORTER_OTLP_ENDPOINT", cfg.OTLPEndpoint, true); err != nil {
		return TelemetryConfig{}, err
	}
	return cfg, nil
}

// validRelease accepts an empty release or a commit-like name safe in a log
// field.
func validRelease(release string) bool {
	if len(release) > 64 {
		return false
	}
	for _, c := range release {
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if !letter && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}
