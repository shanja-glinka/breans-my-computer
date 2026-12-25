package hostworker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

type overMemory struct{}

func (overMemory) Error() string     { return "over memory" }
func (overMemory) MemoryLimit() bool { return true }

type failedStart struct{ cause error }

func (e failedStart) Error() string    { return "start process: " + e.cause.Error() }
func (e failedStart) NotStarted() bool { return true }
func (e failedStart) Unwrap() error    { return e.cause }

type refusedLaunch struct{ cause error }

func (e refusedLaunch) Error() string       { return e.cause.Error() }
func (e refusedLaunch) Unwrap() error       { return e.cause }
func (refusedLaunch) LauncherRefused() bool { return true }

// TestTheReceiptNamesHowTheProgramEnded (IMPL-119): each end of a program has its own word, a lost work folder is not a missing program, and only
// what the host cannot name stays executor_error.
func TestTheReceiptNamesHowTheProgramEnded(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "no-such-cli")
	_, lookup := exec.LookPath(missing)
	start := exec.CommandContext(context.Background(), missing).Start()
	noFolder := exec.CommandContext(context.Background(), "/bin/sh", "-c", "true")
	noFolder.Dir = missing
	folder := noFolder.Start()
	crash := exec.CommandContext(context.Background(), "/bin/sh", "-c", "exit 3").Run()
	killed := exec.CommandContext(context.Background(), "/bin/sh", "-c", "kill -9 $$").Run()
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"memory":                 {fmt.Errorf("process codex: %w", errors.Join(overMemory{}, errors.New("cleanup"))), "memory_limit"},
		"missing at the start":   {fmt.Errorf("process codex: %w", failedStart{start}), "cli_missing"},
		"missing on the path":    {exec.ErrNotFound, "cli_missing"},
		"a missing work folder":  {failedStart{folder}, "start_failed"},
		"not permitted to start": {failedStart{errors.New("operation not permitted")}, "start_failed"},
		"an exit with an error":  {fmt.Errorf("process codex: %w", crash), "cli_crashed"},
		"killed by a signal":     {killed, "cli_crashed"},
		"unknown":                {errors.New("the stream ended early"), "executor_error"},
	} {
		if c.err == nil {
			t.Fatalf("%s: the case has no error", name)
		}
		if got := failureCode(c.err); got != c.want {
			t.Errorf("%s: %q, want %q (%v)", name, got, c.want, c.err)
		}
	}
	if got := notStartedCode(errors.Join(ports.ErrNotStarted, lookup)); got != "cli_missing" {
		t.Errorf("a program that is not found before the turn: %q (%v)", got, lookup)
	}
	_, stat := os.Stat(missing)
	if got := notStartedCode(errors.Join(ports.ErrNotStarted, &exec.Error{Name: missing, Err: stat})); got != "cli_missing" {
		t.Errorf("a program gone before its start: %q (%v)", got, stat)
	}
	if got := notStartedCode(errors.Join(errors.New("codex_turn_failed"), ports.ErrNotStarted, fmt.Errorf("process codex: %w", crash))); got != "cli_crashed" {
		t.Errorf("a program that closed before it asked the model: %q", got)
	}
	refused := exec.CommandContext(context.Background(), "/bin/sh", "-c", "exit 126").Run()
	if got := notStartedCode(fmt.Errorf("process codex: %w", errors.Join(ports.ErrNotStarted, refusedLaunch{refused}))); got != "cli_not_started" {
		t.Errorf("a launcher that refused the run: %q (%v)", got, refused)
	}
	if got := notStartedCode(errors.Join(ports.ErrNotStarted, errors.New("profile refused"))); got != "cli_not_started" {
		t.Errorf("another refusal before the turn: %q", got)
	}
}
