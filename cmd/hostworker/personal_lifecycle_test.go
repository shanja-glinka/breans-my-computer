package main

import (
	"errors"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
)

// TestWorkerLockAdmitsOneWorker checks that a second worker of the same computer is refused while the first holds
// state/worker.lock, and that the lock is free again once the first one releases it (IMPL-059 B15c).
func TestWorkerLockAdmitsOneWorker(t *testing.T) {
	t.Parallel()
	layout := personalupdate.Layout{Home: t.TempDir()}
	first, err := lockWorker(layout)
	if err != nil {
		t.Fatalf("first worker: %v", err)
	}
	if _, err := lockWorker(layout); err == nil {
		t.Fatal("a second worker took state/worker.lock while the first held it")
	}
	if err := first.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	again, err := lockWorker(layout)
	if err != nil {
		t.Fatalf("worker after the release: %v", err)
	}
	_ = again.Release()
}

// TestProgramStatusReportsTheRecordedState checks that the status of the updater reaches the registration and the poll as
// the program reports it, and that nothing is reported when no status is recorded.
func TestProgramStatusReportsTheRecordedState(t *testing.T) {
	t.Parallel()
	layout := personalupdate.Layout{Home: t.TempDir()}
	st := layout.State()
	report := programStatus(st)
	if got := report(); got != nil {
		t.Fatalf("status before any record = %+v, want nil", got)
	}
	since := time.Date(2026, 10, 14, 8, 0, 0, 0, time.UTC)
	if err := st.SetStatus(personalupdate.StateDeferred, "live_sessions", "0123456789ab", 2, since); err != nil {
		t.Fatal(err)
	}
	got := report()
	if got == nil || got.State != personalupdate.StateDeferred || got.Reason != "live_sessions" || !got.Since.Equal(since) {
		t.Fatalf("status = %+v", got)
	}
}

// TestExitStatusCarriesTheCode checks that the restart status is an error that carries its code, so that main can exit with
// it after the shutdown order (IMPL-059 B15c).
func TestExitStatusCarriesTheCode(t *testing.T) {
	t.Parallel()
	var err error = exitStatus(75)
	var status exitStatus
	if !errors.As(err, &status) || int(status) != 75 {
		t.Fatalf("errors.As = %v, status = %d", errors.As(err, &status), status)
	}
}
