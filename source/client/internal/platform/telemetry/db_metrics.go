package telemetry

import "github.com/prometheus/client_golang/prometheus"

type dbMetrics struct {
	duration *prometheus.HistogramVec
	errors   *prometheus.CounterVec
}

func newDBMetrics(r prometheus.Registerer, labels prometheus.Labels) dbMetrics {
	m := dbMetrics{
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "threads_db_query_duration_seconds", Help: "SQL query latency by sqlc query name (other: unnamed SQL).",
			ConstLabels: labels, Buckets: []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 5},
		}, []string{"query"}),
		errors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "threads_db_query_errors_total", Help: "SQL queries that failed, by sqlc query name; no rows is not a failure.", ConstLabels: labels,
		}, []string{"query"}),
	}
	r.MustRegister(m.duration, m.errors)
	return m
}
