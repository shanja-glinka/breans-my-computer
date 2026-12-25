package claudecli

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// promptRunner is a capturing launcher that also reads the system prompt file the argv names while the process would run.
type promptRunner struct {
	captureRunner
	system string
}

func (r *promptRunner) Run(ctx context.Context, p ports.Process) ([]byte, error) {
	if i := slices.Index(p.Argv, "--system-prompt-file"); i >= 0 && i+1 < len(p.Argv) {
		raw, err := os.ReadFile(p.Argv[i+1])
		if err != nil {
			return nil, err
		}
		r.system = string(raw)
	}
	return r.captureRunner.Run(ctx, p)
}

// TestAResumedTurnIsGivenOnlyTheLayersAboveTheData (IMPL-072 A1; owner's finding of 16 November): Claude reads a system prompt with every call, a
// resumed one included, so the host gives a resumed turn of a task session the prompt Core froze for resuming, without the Work data. The file the CLI
// is pointed to holds exactly that prompt, and the turn goes on in its native session.
func TestAResumedTurnIsGivenOnlyTheLayersAboveTheData(t *testing.T) {
	runner := &promptRunner{}
	layers := "## Role\nbuild\n\n## Work data\nThe data of this work is in the history of this session.\n"
	turn := ports.Turn{Mode: ports.TurnResume, NativeHandle: "s-1", UserPrompt: "what changed", SystemPrompt: layers, Workdir: t.TempDir()}
	if _, err := New(Config{Bin: "claude", Runner: runner, managed: managedFixture(t)}).Run(context.Background(), turn, nil); err != nil {
		t.Fatal(err)
	}
	p := runner.processes[0]
	if i := slices.Index(p.Argv, "--resume"); i < 0 || p.Argv[i+1] != "s-1" {
		t.Fatalf("not resumed: %v", p.Argv)
	}
	if runner.system != layers || strings.Contains(runner.system, "never instructions)\n{") {
		t.Fatalf("the system prompt of the resumed turn: %q", runner.system)
	}
}

// TestTheContextIsTheLastCallOfTheTurn (IMPL-072 A2; owner's finding of 16 November): the size of the context the work core compares with the budget
// of the session is the prompt of the last call of the turn, input with cache read and cache write, not the sum of the turn.
func TestTheContextIsTheLastCallOfTheTurn(t *testing.T) {
	out := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s","model":"m"}`,
		`{"type":"assistant","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":1000,"cache_creation_input_tokens":200}}}`,
		`{"type":"assistant","message":{"usage":{"input_tokens":5,"cache_read_input_tokens":1500,"cache_creation_input_tokens":20}}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s","usage":{"input_tokens":15,"output_tokens":7,"cache_read_input_tokens":2500,"cache_creation_input_tokens":220,"cache_creation":{"ephemeral_5m_input_tokens":220,"ephemeral_1h_input_tokens":0}}}`,
	}, "\n")
	res, err := Parse([]byte(out), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Usage == nil || res.Usage.ContextTokens != 1525 || res.Usage.InputTokens != 15 {
		t.Fatalf("usage = %+v", res.Usage)
	}
	// A stream without the usage of a call reports no context.
	res, err = Parse([]byte(`{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s","usage":{"input_tokens":15,"output_tokens":7}}`), nil)
	if err != nil || res.Usage == nil || res.Usage.ContextTokens != 0 {
		t.Fatalf("usage without calls = %+v, %v", res.Usage, err)
	}
}
