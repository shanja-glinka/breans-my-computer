// Package logging builds the process logger on log/slog: JSON records with
// "service", "release", "processRunId" and a stable "event" name,
// requestId/traceId/spanId from the context, and an optional asynchronous
// writer that never blocks the caller (see
// docs/convetions/backend/OBSERVABILITY.md).
package logging
