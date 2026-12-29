package hostworker_test

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// pollingLink answers every registration and counts the polls. Its other methods are nil and must not be called here.
type pollingLink struct {
	ports.HostLink
	mu            sync.Mutex
	polls         int
	registrations []ports.HostRegistration
}

func (l *pollingLink) Register(_ context.Context, r ports.HostRegistration) (result ports.RegistrationResult, lease, pollTimeout time.Duration, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.registrations = append(l.registrations, r)
	return ports.RegistrationResult{Generation: r.Generation}, time.Minute, time.Second, nil
}

func (l *pollingLink) Poll(ctx context.Context) (ports.Envelope, bool, error) {
	l.mu.Lock()
	l.polls++
	l.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-time.After(time.Millisecond):
	}
	return ports.Envelope{}, false, nil
}

func (l *pollingLink) pollCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.polls
}

// runWorker starts Run on its own goroutine and returns the channel that receives its result.
func runWorker(ctx context.Context, w *hostworker.Worker) <-chan error {
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	return done
}

func TestFirstInventoryWaitsForStartupProbes(t *testing.T) {
	for _, delay := range []time.Duration{3 * time.Second, time.Minute} {
		t.Run(delay.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				pending := func() bool { return time.Since(start) < delay }
				link := &pollingLink{}
				w := hostworker.New(link, hostworker.Config{
					HostID: "h", Journal: journal(t), Personal: true,
					Executors: map[string]ports.CLIExecutor{"codex": &cli{digest: "d1"}},
					WorkCore: func() hostworker.WorkCoreState {
						return hostworker.WorkCoreState{Enabled: true, Live: !pending()}
					},
					StartupProbesPending: pending,
				}, slog.New(slog.DiscardHandler))
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := runWorker(ctx, w)
				synctest.Wait()
				if link.registrationCount() != 0 || link.pollCount() != 0 {
					t.Fatal("work admitted before startup probes")
				}
				<-w.Ready()
				synctest.Wait()
				if elapsed := time.Since(start); elapsed != min(delay, 20*time.Second) || link.registrationCount() != 1 || link.pollCount() == 0 {
					t.Fatalf("first poll at %v, registrations=%d polls=%d", elapsed, link.registrationCount(), link.pollCount())
				}
				if got := slices.Contains(link.workCoreFeatures(t), workbridgev1.CapabilityWorkCore); got != (delay <= 20*time.Second) {
					t.Fatalf("first inventory advertised live Work core: %v", got)
				}
				cancel()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// TestWorkerReadyAndRegistrationStatus checks that Ready closes once the worker runs its main loop, and that the registration
// carries the update status of the personal program.
func TestWorkerReadyAndRegistrationStatus(t *testing.T) {
	t.Parallel()
	link := &pollingLink{}
	since := time.Date(2026, 10, 14, 9, 30, 0, 0, time.UTC)
	w := hostworker.New(link, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Backoff: time.Millisecond,
		Program: func() *ports.ProgramStatus {
			return &ports.ProgramStatus{State: "deferred", Reason: "running", Since: since}
		},
	}, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(context.Background())
	done := runWorker(ctx, w)
	select {
	case <-w.Ready():
	case <-time.After(5 * time.Second):
		t.Fatal("the worker never became ready")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
	link.mu.Lock()
	defer link.mu.Unlock()
	if len(link.registrations) == 0 {
		t.Fatal("no registration")
	}
	got := link.registrations[0].Program
	if got == nil || got.State != "deferred" || got.Reason != "running" || !got.Since.Equal(since) {
		t.Fatalf("registration program = %+v", got)
	}
}

// TestWorkerPollsOnlyWhileTheGateIsOpen checks that a closed barrier admits no poll: the worker waits, and it polls again
// once the gate opens. A stop ends the wait.
func TestWorkerPollsOnlyWhileTheGateIsOpen(t *testing.T) {
	t.Parallel()
	link := &pollingLink{}
	gate := hostworker.NewGate()
	if err := gate.Drain(context.Background(), time.Second); err != nil {
		t.Fatalf("drain of an idle gate: %v", err)
	}
	w := hostworker.New(link, hostworker.Config{HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Backoff: time.Millisecond, Gate: gate}, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runWorker(ctx, w)
	waitReady(t, w)
	time.Sleep(30 * time.Millisecond)
	if n := link.pollCount(); n != 0 {
		t.Fatalf("%d polls while the gate was closed", n)
	}
	gate.Open()
	deadline := time.Now().Add(5 * time.Second)
	for link.pollCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no poll after the gate opened")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
}

// waitReady waits until the worker reports ready.
func waitReady(t *testing.T, w *hostworker.Worker) {
	t.Helper()
	select {
	case <-w.Ready():
	case <-time.After(5 * time.Second):
		t.Fatal("the worker never became ready")
	}
}

func TestVariableRegistryNeedsNoTerminalOrExecutor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ personal, installed, want bool }{
		{false, true, false},
		{true, false, false},
		{true, true, true},
	} {
		link := &pollingLink{}
		w := hostworker.New(link, hostworker.Config{
			HostID: "h", Personal: tc.personal, SupportsVariables: tc.installed, Journal: journal(t),
		}, slog.New(slog.DiscardHandler))
		if err := w.Register(t.Context()); err != nil {
			t.Fatal(err)
		}
		reg := link.registrations[0]
		if reg.SupportsVariables != tc.want || reg.WorkShell || len(reg.Executors) != 0 {
			t.Fatalf("personal = %v, installed = %v: variable support = %v, shell = %v, executors = %d", tc.personal, tc.installed, reg.SupportsVariables, reg.WorkShell, len(reg.Executors))
		}
	}
}
