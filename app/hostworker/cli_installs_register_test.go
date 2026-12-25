package hostworker_test

import (
	"context"
	"log/slog"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// lateCLI is a CLI whose checked copy is not there until the install finishes.
type lateCLI struct {
	*cli
	installed atomic.Bool
}

func (c *lateCLI) Probe(ctx context.Context) (ports.Capabilities, error) {
	if !c.installed.Load() {
		return ports.Capabilities{}, &exec.Error{Name: "codex", Err: exec.ErrNotFound}
	}
	return c.cli.Probe(ctx)
}

// TestProviderIsAnnouncedAfterTheBackgroundInstallWithoutRestart is the D-173 item 7 ordering end to end: the program registers
// first (the provider is reported as installing, with its progress, and nothing is announced), the install runs only then, and
// when the copy is there the worker announces the provider again under a new generation, in the same process.
func TestProviderIsAnnouncedAfterTheBackgroundInstallWithoutRestart(t *testing.T) {
	l := &link{}
	late := &lateCLI{cli: &cli{l: l}}
	issues := hostworker.NewProviderIssues()
	since := time.Unix(1_800_000_000, 0)
	program := issues.Program(func() *ports.ProgramStatus { return &ports.ProgramStatus{State: "current", Since: since} })
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Backoff: time.Millisecond, Issues: issues, Program: program,
		Executors:  map[string]ports.CLIExecutor{"codex": late},
		Principals: []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
	}, slog.New(slog.DiscardHandler))
	registered := func() int {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.registrations)
	}
	var registeredWhenStarted atomic.Int32
	inProgress := make(chan struct{})
	release := make(chan struct{})
	var reported atomic.Pointer[[]clisupport.ProviderIssue]
	installs := hostworker.CLIInstalls{
		Jobs: []hostworker.CLIInstall{{Executor: "codex", Run: func(_ context.Context, progress func(int)) error {
			registeredWhenStarted.Store(int32(registered()))
			progress(34)
			providers := program().Providers
			reported.Store(&providers)
			close(inProgress)
			<-release
			late.installed.Store(true)
			return nil
		}}},
		Issues: issues, Ready: w.Ready(), Reannounce: w.Register, Backoff: func(int) time.Duration { return time.Millisecond },
	}
	installs.Begin()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = w.Run(ctx); close(done) }()
	go installs.Run(ctx)
	select {
	case <-inProgress:
	case <-time.After(5 * time.Second):
		t.Fatal("the install never started")
	}
	if registeredWhenStarted.Load() < 1 {
		t.Fatal("the install started before the program registered")
	}
	l.mu.Lock()
	first := l.registrations[0]
	l.mu.Unlock()
	if len(first.Executors) != 0 {
		t.Fatalf("nothing is announced while the copy is installing: %+v", first.Executors)
	}
	if first.Program == nil || len(first.Program.Providers) != 1 || first.Program.Providers[0] != (clisupport.ProviderIssue{Executor: "codex", Reason: clisupport.IssueInstalling}) {
		t.Fatalf("the first registration reports the install: %+v", first.Program)
	}
	if got := *reported.Load(); len(got) != 1 || got[0].Progress != 34 || got[0].Reason != clisupport.IssueInstalling {
		t.Fatalf("progress in the report: %+v", got)
	}
	close(release)
	deadline := time.After(5 * time.Second)
	for {
		l.mu.Lock()
		last := l.registrations[len(l.registrations)-1]
		l.mu.Unlock()
		if len(last.Executors) == 1 && last.Executors[0].Executor == "codex" {
			if last.Program == nil || len(last.Program.Providers) != 0 {
				t.Fatalf("the announcement after the install carries no reason: %+v", last.Program)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("the provider was not announced after the install")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	<-done
}
