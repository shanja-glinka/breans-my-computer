package telemetry

import (
	"context"
	"sync/atomic"
	"time"
)

// RequestObservation counts the work one request caused: SQL queries, their
// time and failures, and GraphQL resolver calls. [Telemetry.HTTP] binds one
// to every request context (the GraphQL extension binds one when it is
// absent); the pgx tracer and the extension add to it from the context.
// Counters are atomics, so resolvers running in parallel may add to it; its
// size is fixed whatever the request does.
type RequestObservation struct {
	sqlCount      atomic.Int64
	sqlDurationUs atomic.Int64
	sqlErrors     atomic.Int64
	resolverCount atomic.Int64
	operation     atomic.Pointer[string]
}

// ObservationSnapshot is a copy of the counters of a [RequestObservation].
type ObservationSnapshot struct {
	// SQLCount is the number of queries run.
	SQLCount int64
	// SQLDuration is their total time.
	SQLDuration time.Duration
	// SQLErrors is the number of queries that failed.
	SQLErrors int64
	// ResolverCount is the number of resolver (not plain field) calls.
	ResolverCount int64
}

type observationKey struct{}

// WithRequestObservation binds a new [RequestObservation] to ctx.
func WithRequestObservation(ctx context.Context) (context.Context, *RequestObservation) {
	o := &RequestObservation{}
	return context.WithValue(ctx, observationKey{}, o), o
}

// RequestObservationFrom returns the observation bound to ctx, or nil.
func RequestObservationFrom(ctx context.Context) *RequestObservation {
	o, _ := ctx.Value(observationKey{}).(*RequestObservation)
	return o
}

// AddQuery counts one query of duration d; failed counts it as an error.
// A nil observation counts nothing.
func (o *RequestObservation) AddQuery(d time.Duration, failed bool) {
	if o == nil {
		return
	}
	o.sqlCount.Add(1)
	o.sqlDurationUs.Add(d.Microseconds())
	if failed {
		o.sqlErrors.Add(1)
	}
}

// AddResolver counts one resolver call. A nil observation counts nothing.
func (o *RequestObservation) AddResolver() {
	if o != nil {
		o.resolverCount.Add(1)
	}
}

// SetOperation records the GraphQL operation the request runs, so a slow
// or failed query can name it.
func (o *RequestObservation) SetOperation(name string) {
	if o != nil {
		o.operation.Store(&name)
	}
}

// Operation returns the name recorded by SetOperation, or "".
func (o *RequestObservation) Operation() string {
	if o == nil {
		return ""
	}
	if name := o.operation.Load(); name != nil {
		return *name
	}
	return ""
}

// Snapshot copies the counters; a nil observation reads as zero.
func (o *RequestObservation) Snapshot() ObservationSnapshot {
	if o == nil {
		return ObservationSnapshot{}
	}
	return ObservationSnapshot{
		SQLCount:      o.sqlCount.Load(),
		SQLDuration:   time.Duration(o.sqlDurationUs.Load()) * time.Microsecond,
		SQLErrors:     o.sqlErrors.Load(),
		ResolverCount: o.resolverCount.Load(),
	}
}

// durationMs renders d as milliseconds with microsecond precision.
func durationMs(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000
}
