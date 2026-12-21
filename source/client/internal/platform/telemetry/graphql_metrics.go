package telemetry

import "github.com/prometheus/client_golang/prometheus"

type graphqlMetrics struct {
	duration *prometheus.HistogramVec
	errors   *prometheus.CounterVec
}

func newGraphQLMetrics(r prometheus.Registerer, labels prometheus.Labels) graphqlMetrics {
	m := graphqlMetrics{
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "threads_graphql_operation_duration_seconds", Help: "GraphQL owner operation latency by operation name, type and outcome.",
			ConstLabels: labels, Buckets: latencyBuckets(),
		}, []string{"operation", "type", "outcome"}),
		errors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "threads_graphql_errors_total", Help: "GraphQL errors returned by an owner, by operation and error code.", ConstLabels: labels,
		}, []string{"operation", "code"}),
	}
	r.MustRegister(m.duration, m.errors)
	return m
}
