package claudecli_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
)

// endedCLI is the exit of a CLI that ended by itself, as the process runner reports it.
type endedCLI struct{}

func (endedCLI) Error() string { return "process exited with code 1" }
func (endedCLI) ExitCode() int { return 1 }

// failingRunner answers the version probe and fails the model run with out and err.
type failingRunner struct {
	out []byte
	err error
}

func (failingRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/claude"}, nil
}

func (r failingRunner) Run(_ context.Context, p ports.Process) ([]byte, error) {
	if slices.Contains(p.Argv, "--version") {
		return []byte(claudecli.PinnedVersion + " (Claude Code)\n"), nil
	}
	return r.out, r.err
}

// TestOnlyAnEndedCLIProvesTheTurnUnsent: a CLI that ended by itself before any assistant message
// is a no_send; a run ended by a worker restart, its timeout or an output overflow returns no
// output, and that silence proves nothing (IMPL-060: a restart reported a running turn no_send).
func TestOnlyAnEndedCLIProvesTheTurnUnsent(t *testing.T) {
	t.Parallel()
	run := func(r failingRunner) error {
		_, err := claudecli.New(claudecli.Config{Bin: "claude", Runner: r}).Run(t.Context(), ports.Turn{UserPrompt: "hi"}, nil)
		return err
	}
	if err := run(failingRunner{out: []byte(`{"type":"system","subtype":"init"}`), err: endedCLI{}}); !errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("an ended CLI without an answer: %v, want ErrNotStarted", err)
	}
	if err := run(failingRunner{out: []byte(`{"type":"assistant","message":{}}`), err: endedCLI{}}); err == nil || errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("an answered turn was reported unsent: %v", err)
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, errors.New("process exceeded output byte limit")} {
		if err := run(failingRunner{err: cause}); err == nil || errors.Is(err, ports.ErrNotStarted) || !errors.Is(err, cause) {
			t.Errorf("%v: got %v, want the cause and no proof of no_send", cause, err)
		}
	}
}
