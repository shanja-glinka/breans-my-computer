package codexcli_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

// exitStatus is the exit of a CLI that ended by itself, as the process runner reports it.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("process exited with code %d", int(e)) }
func (e exitStatus) ExitCode() int { return int(e) }

type failedRunner struct{}

func (failedRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/codex"}, nil
}

func (failedRunner) Run(context.Context, ports.Process) ([]byte, error) {
	return []byte(`{"type":"thread.started","thread_id":"t"}` + "\n" + `{"type":"turn.failed","error":{"message":"invalid_json_schema: synthetic"}}`), exitStatus(1)
}

// TestFailedCLIKeepsItsOwnReport: a CLI that exits non-zero after reporting
// turn.failed returns that report (owner report of 5 Oct 2026: only
// process_exit_1 reached the logs).
func TestFailedCLIKeepsItsOwnReport(t *testing.T) {
	t.Parallel()
	_, err := codexcli.New(codexcli.Config{Bin: "codex", Runner: failedRunner{}}).Run(context.Background(), ports.Turn{Workdir: t.TempDir()}, nil)
	var report *codexcli.Error
	if !errors.As(err, &report) || report.Safe() != "codex_turn_failed" || !strings.Contains(err.Error(), "invalid_json_schema") {
		t.Fatalf("the CLI's own report was lost: %v", err)
	}
}

type startedRunner struct{}

func (startedRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/codex"}, nil
}

func (startedRunner) Run(context.Context, ports.Process) ([]byte, error) {
	return []byte(`{"type":"turn.started"}` + "\n" + `{"type":"turn.failed","error":{"message":"stream disconnected"}}`), exitStatus(1)
}

// TestCLIFailureBeforeTheTurnIsNotSent: a CLI that failed before
// turn.started never reached the provider (no_send returns the
// reservation); one that started the turn may have spent and is not.
func TestCLIFailureBeforeTheTurnIsNotSent(t *testing.T) {
	t.Parallel()
	_, err := codexcli.New(codexcli.Config{Bin: "codex", Runner: failedRunner{}}).Run(context.Background(), ports.Turn{Workdir: t.TempDir()}, nil)
	if !errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("a failure before turn.started was not proven unsent: %v", err)
	}
	// The exit status goes with the proof: the receipt names the crash by it (hostworker, notStartedCode).
	var exit interface{ ExitCode() int }
	if !errors.As(err, &exit) || exit.ExitCode() == 0 {
		t.Fatalf("the exit status of an unsent turn was lost: %v", err)
	}
	_, err = codexcli.New(codexcli.Config{Bin: "codex", Runner: startedRunner{}}).Run(context.Background(), ports.Turn{Workdir: t.TempDir()}, nil)
	if err == nil || errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("a started turn was reported unsent: %v", err)
	}
}

// TestAFailedTurnThatStartedStillReportsItsStart (IMPL-077 R8-02): the events of a CLI that exited non-zero after turn.started reach the
// host with the failure, so Messenger can show that the agent began the turn; one that never started sends none.
func TestAFailedTurnThatStartedStillReportsItsStart(t *testing.T) {
	t.Parallel()
	run := func(runner ports.ProcessRunner) []string {
		events := make(chan ports.TurnEvent, 16)
		_, _ = codexcli.New(codexcli.Config{Bin: "codex", Runner: runner}).Run(context.Background(), ports.Turn{Workdir: t.TempDir()}, events)
		close(events)
		var types []string
		for ev := range events {
			types = append(types, ev.Type)
		}
		return types
	}
	if got := run(startedRunner{}); len(got) != 2 || got[0] != "turn.started" {
		t.Fatalf("a started turn lost its events: %v", got)
	}
	if got := run(failedRunner{}); len(got) != 0 {
		t.Fatalf("a turn that never started sent events: %v", got)
	}
}

// outRunner exits non-zero with a fixed stream.
type outRunner struct{ out string }

func (outRunner) Resolve(string) (ports.Binary, error) { return ports.Binary{Path: "/cli/codex"}, nil }

func (r outRunner) Run(context.Context, ports.Process) ([]byte, error) {
	return []byte(r.out), exitStatus(1)
}

// TestTheStartIsReadFromTheParsedStream (round 9 R8-02): the same event with spaces is a start; a field of another event is not.
func TestTheStartIsReadFromTheParsedStream(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		out     string
		started bool
	}{
		"spaced": {"{\"type\": \"turn.started\"}\n{ \"type\" : \"turn.failed\", \"error\": {\"message\": \"x\"}}", true},
		"nested": {"{\"type\":\"thread.started\",\"details\":{\"type\":\"turn.started\"}}\n{\"type\":\"turn.failed\",\"error\":{\"message\":\"x\"}}", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			events := make(chan ports.TurnEvent, 16)
			_, err := codexcli.New(codexcli.Config{Bin: "codex", Runner: outRunner{tc.out}}).Run(context.Background(), ports.Turn{Workdir: t.TempDir()}, events)
			close(events)
			if notStarted := errors.Is(err, ports.ErrNotStarted); notStarted == tc.started {
				t.Fatalf("not started = %v, want %v: %v", notStarted, !tc.started, err)
			}
			if got := len(events) > 0; got != tc.started {
				t.Fatalf("events handed over = %v, want %v", got, tc.started)
			}
		})
	}
}

// TestAFailureWithoutAStartIsNoProofOfOne (round 10 R10-01, R8-02): turn.failed forwarded alone would mark a start, and a line Parse
// cannot decode is no turn.started for the classification of the exit either.
func TestAFailureWithoutAStartIsNoProofOfOne(t *testing.T) {
	t.Parallel()
	events := make(chan ports.TurnEvent, 4)
	_, _ = codexcli.Parse([]byte("{\"type\":\"turn.failed\",\"error\":{\"message\":\"x\"}}\n"), events)
	close(events)
	if len(events) != 0 {
		t.Fatalf("a failure without a start was forwarded: %d events", len(events))
	}
	_, err := codexcli.New(codexcli.Config{Bin: "codex", Runner: outRunner{"{\"type\":\"turn.started\",\"thread_id\":7}\n"}}).Run(context.Background(), ports.Turn{Workdir: t.TempDir()}, nil)
	if !errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("a start Parse cannot read counted as one: %v", err)
	}
}

type interruptedRunner struct{ err error }

func (interruptedRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/codex"}, nil
}

// Run returns what the process runner returns for a run it ended: no output, only the reason.
func (r interruptedRunner) Run(context.Context, ports.Process) ([]byte, error) { return nil, r.err }

// TestInterruptedRunIsNotProvenUnsent: a run ended by a worker restart or by the turn's timeout
// returns no output, and that silence does not prove that nothing was sent (IMPL-060: a running
// turn was reported no_send cli_not_started after `pm2 restart threads-hostworker`).
func TestInterruptedRunIsNotProvenUnsent(t *testing.T) {
	t.Parallel()
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, errors.New("process exceeded output byte limit")} {
		_, err := codexcli.New(codexcli.Config{Bin: "codex", Runner: interruptedRunner{err: cause}}).Run(context.Background(), ports.Turn{Workdir: t.TempDir()}, nil)
		if err == nil || errors.Is(err, ports.ErrNotStarted) || !errors.Is(err, cause) {
			t.Errorf("%v: got %v, want the cause and no proof of no_send", cause, err)
		}
	}
}
