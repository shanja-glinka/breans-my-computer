package hostworker

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// probeLogSink is a log sink the test reads while the worker writes it.
type probeLogSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *probeLogSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *probeLogSink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// tailedProbeError is a failed probe whose CLI wrote its own error to stderr, as processhost.ExitError carries it.
type tailedProbeError struct{ tail string }

func (tailedProbeError) Error() string        { return "claude probe: synthetic-private-detail" }
func (e tailedProbeError) StderrTail() string { return e.tail }

// A failed probe exposes only the recognized diagnosis.
func TestAFailedWorkProbeLogsOnlySafeCodes(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	var logs probeLogSink
	f.w.log = slog.New(slog.NewTextHandler(&logs, nil))
	long := strings.Repeat("x", 5000) + " setup token is missing: Bearer synthetic-secret-in-stderr"
	var failure error = tailedProbeError{tail: long}
	f.exec.probeErr.Store(&failure)
	f.w.Probe(context.Background())
	out := logs.String()
	if !strings.Contains(out, "work folder probe failed") || !strings.Contains(out, "auth_required") {
		t.Fatalf("the failed probe does not log its code: %s", out)
	}
	if strings.Contains(out, "synthetic-secret-in-stderr") || strings.Contains(out, "synthetic-private-detail") || strings.Contains(out, "setup token is missing") {
		t.Fatal("probe diagnostics published raw CLI or error text")
	}
}

// An unclassified failure has a fixed code.
func TestUnclassifiedWorkProbeLogsFixedCode(t *testing.T) {
	t.Parallel()
	if got := workProbeFailure(errors.New("plain failure")); got != "probe_failed" {
		t.Fatalf("unclassified probe failure has code %q", got)
	}
}

type exitedProbeError struct{ tailedProbeError }

func (exitedProbeError) ExitStatus() int { return 1 }

func TestUnknownProbeStderrKeepsOnlyExitCode(t *testing.T) {
	for _, raw := range []string{"unexpected access failure synthetic-token-a", "other failure synthetic-token-b"} {
		if got := workProbeFailure(exitedProbeError{tailedProbeError{tail: raw}}); got != "exit=1" {
			t.Fatalf("unexpected probe diagnostic: %q", got)
		}
	}
}
