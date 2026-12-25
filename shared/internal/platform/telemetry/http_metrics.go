package telemetry

import "github.com/prometheus/client_golang/prometheus"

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
