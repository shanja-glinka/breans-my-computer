package hostworker_test

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

type coldCLI struct {
	*cli
	name    string
	blocked string
	calls   atomic.Int32
}

func (c *coldCLI) Probe(context.Context) (ports.Capabilities, error) {
	if n := c.calls.Add(1); c.name == "codex" && n <= 2 {
		return ports.Capabilities{}, errors.New("cold CLI")
	}
	return ports.Capabilities{Executor: c.name, CLIVersion: "0.177.3", BinaryDigest: c.name, Blocked: c.blocked}, nil
}

func TestSystemWorkerRecoversOnlyFailedProbesAfterPartialRegistration(t *testing.T) {
	t.Parallel()
	l := &link{}
	codex := &coldCLI{cli: &cli{l: l}, name: "codex"}
	healthy := &coldCLI{cli: &cli{l: l}, name: "healthy"}
	blocked := &coldCLI{cli: &cli{l: l}, name: "blocked", blocked: "version"}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), NativeTools: true, Backoff: time.Millisecond,
		Executors: map[string]ports.CLIExecutor{"codex": codex, "healthy": healthy, "blocked": blocked},
	}, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	select {
	case <-ctx.Done():
		t.Fatal("partial registration did not become ready")
	case <-w.Ready():
	}
	if initial := w.RegisteredVersions(); len(initial) != 1 || initial["healthy"] == "" {
		t.Fatalf("initial inventory %v", initial)
	}
	retried := make(chan struct{})
	go func() {
		w.RetryUnavailable(ctx, time.Millisecond)
		close(retried)
	}()
	for w.RegisteredVersions()["codex"] == "" && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-retried
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := w.RegisteredVersions(); len(got) != 2 || got["codex"] != "0.177.3" || got["healthy"] == "" {
		t.Fatalf("recovered inventory %v", got)
	}
	if len(l.registrations) != 2 || codex.calls.Load() != 3 || healthy.calls.Load() != 1 || blocked.calls.Load() != 1 {
		t.Fatalf("registrations %d, probes codex %d healthy %d blocked %d", len(l.registrations), codex.calls.Load(), healthy.calls.Load(), blocked.calls.Load())
	}
}

// A refused start-up registration reaches the hook once per attempt: the personal program reads its approved providers on it.
func TestRegisterFailedHookSeesEachRefusedStartupRegistration(t *testing.T) {
	var failed atomic.Int32
	l := &link{failRegistrations: 2}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Backoff: time.Millisecond,
		RegisterFailed: func(error) { failed.Add(1) },
	}, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = w.Run(ctx)
		close(done)
	}()
	deadline := time.After(5 * time.Second)
	for {
		l.mu.Lock()
		n := len(l.registrations)
		l.mu.Unlock()
		if n >= 3 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("the worker did not register after the refusals")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	<-done
	if got := failed.Load(); got != 2 {
		t.Fatalf("hook calls = %d, want 2", got)
	}
}
