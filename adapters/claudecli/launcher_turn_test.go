package claudecli_test

import (
	"context"
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
)

// recordingRunner keeps every process it is asked to run.
type recordingRunner struct{ processes []ports.Process }

func (*recordingRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/claude"}, nil
}

func (r *recordingRunner) Run(_ context.Context, p ports.Process) ([]byte, error) {
	r.processes = append(r.processes, p)
	if slices.Contains(p.Argv, "--version") {
		return []byte(claudecli.PinnedVersion + " (Claude Code)\n"), nil
	}
	return []byte(`{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s"}`), nil
}

// IMPL-059 B7: the launcher turn id of an attempt reaches only the process of the turn's own
// model run; the version probe of the same executor keeps no turn id and no hook.
func TestOnlyTheModelRunCarriesTheLauncherTurn(t *testing.T) {
	t.Parallel()
	runner := &recordingRunner{}
	executor := claudecli.New(claudecli.Config{Bin: "claude", Runner: runner})
	if _, err := executor.Probe(t.Context()); err != nil {
		t.Fatal(err)
	}
	called := 0
	turn := ports.Turn{UserPrompt: "hi", Principal: "host-claude", LauncherTurn: "0123456789abcdef0123456789abcdef", Assembled: func() error { called++; return nil }}
	if _, err := executor.Run(t.Context(), turn, nil); err != nil {
		t.Fatal(err)
	}
	if len(runner.processes) != 2 {
		t.Fatalf("processes = %d, want the probe and the run", len(runner.processes))
	}
	if probe := runner.processes[0]; probe.LauncherTurn != "" || probe.Assembled != nil {
		t.Fatalf("the version probe carries a launcher turn: %+v", probe)
	}
	run := runner.processes[1]
	if run.LauncherTurn != turn.LauncherTurn || run.Assembled == nil || run.Principal != "host-claude" {
		t.Fatalf("the model run lost its turn: %+v", run)
	}
	if err := run.Assembled(); err != nil || called != 1 {
		t.Fatalf("hook = %v called %d, want the turn's own hook once", err, called)
	}
}
