package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
)

// New returns a JSON logger writing to w at the given level name
// (debug, info, warn, error, case-insensitive). Unknown names are an error
// so that a typo in LOG_LEVEL is noticed at start-up. Records are written
// synchronously; long-running services use [NewProcess].
func New(w io.Writer, level string) (*slog.Logger, error) {
	lvl, err := parseLevel(level)
	if err != nil {
		return nil, err
	}
	return slog.New(contextHandler{Handler: slog.NewJSONHandler(w, &slog.HandlerOptions{Level: lvl})}), nil
}

// Options configure [NewProcess].
type Options struct {
	// Service is written as "service" on every record, so one log stream can
	// hold several processes.
	Service string
	// Release is written as "release": the deployed commit (APP_RELEASE);
	// empty locally, then omitted.
	Release string
	// ProcessRunID is written as "processRunId": one id per process start,
	// telling a restart apart from the run before it.
	ProcessRunID string
	// Level is the minimal level name (debug, info, warn, error).
	Level string
	// Buffer is how many records may wait for the asynchronous writer; 0
	// writes synchronously.
	Buffer int
}

// Process is the logger of one service process. With a buffer, records are
// handed to a background writer and never wait for the output. Queue/record
// bounds and incomplete sink writes drop records and count them.
type Process struct {
	// Logger is the process logger; request-scoped requestId, traceId and
	// spanId are added from the context of each *Context call.
	Logger *slog.Logger
	writer *AsyncWriter
}

// NewProcess builds the logger of one service process writing JSON to w.
func NewProcess(w io.Writer, opts Options) (*Process, error) {
	lvl, err := parseLevel(opts.Level)
	if err != nil {
		return nil, err
	}
	p := &Process{}
	out := w
	if opts.Buffer > 0 {
		p.writer = NewAsyncWriter(w, opts.Buffer)
		out = p.writer
	}
	var handler slog.Handler = slog.NewJSONHandler(out, &slog.HandlerOptions{Level: lvl})
	var identity []slog.Attr
	for _, attr := range []slog.Attr{
		slog.String("service", opts.Service), slog.String("release", opts.Release), slog.String("processRunId", opts.ProcessRunID),
	} {
		if attr.Value.String() != "" {
			identity = append(identity, attr)
		}
	}
	if len(identity) > 0 {
		handler = handler.WithAttrs(identity)
	}
	p.Logger = slog.New(contextHandler{Handler: handler})
	return p, nil
}

// Dropped reports records discarded by queue/size bounds or incomplete sink
// writes. It does not count pending records as successfully delivered.
func (p *Process) Dropped() uint64 {
	if p.writer == nil {
		return 0
	}
	return p.writer.Dropped()
}

// Close flushes queued records, waiting at most until ctx ends.
func (p *Process) Close(ctx context.Context) {
	if p.writer != nil {
		p.writer.Close(ctx)
	}
}

func parseLevel(level string) (slog.Level, error) {
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(strings.ToUpper(level))); err != nil {
		return 0, fmt.Errorf("parse log level %q: %w", level, err)
	}
	return lvl, nil
}
