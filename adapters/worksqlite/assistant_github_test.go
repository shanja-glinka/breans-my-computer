package worksqlite_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

type assistantGitHubReader struct {
	onRead func()
	calls  []workbridgev1.GitHubReadBody
}

func (r *assistantGitHubReader) ReadGitHub(_ context.Context, body workbridgev1.GitHubReadBody) (string, error) {
	r.calls = append(r.calls, body)
	if r.onRead != nil {
		r.onRead()
	}
	return "private repository text", nil
}

func TestLocalWorkGitHubReadRequiresTheCurrentNativeTurn(t *testing.T) {
	f := openAssistantFixture(t)
	input := f.accept(t, 1)
	req := f.reserve(t, input)
	running := f.observeRunning(t, req)
	reader := &assistantGitHubReader{}
	acts, err := workruntime.NewAssistantAct(f.store, f.store, workruntime.UnavailableAssistantPreview{}, clock.NewSystem())
	if err != nil {
		t.Fatal(err)
	}
	acts.WithGitHub(reader)
	call := workconvv1.ActCall{
		Header: wire.V1(), ExecutionRequestID: req.ExecutionRequestID, NativeTurnID: "native-turn",
		CallID: "github-call", Tool: workbridgev1.GitHubToolName, Arguments: json.RawMessage(`{"op":"repos"}`),
	}
	wrong := call
	wrong.NativeTurnID = "another-turn"
	if _, err := acts.ExecuteCall(t.Context(), wrong); err == nil || len(reader.calls) != 0 {
		t.Fatalf("another native turn read GitHub: %v", err)
	}
	out, err := acts.ExecuteCall(t.Context(), call)
	if err != nil || !out.MatchesCall(call) || out.GitHub == nil || out.GitHub.Text != "private repository text" ||
		len(reader.calls) != 1 || reader.calls[0].WorkID != workID {
		t.Fatalf("github read: %+v %v, forwarded %+v", out, err, reader.calls)
	}
	if countRows(t, f.dir, "SELECT count(*) FROM assistant_publications") != 0 {
		t.Fatal("the read became a visible publication")
	}
	reader.onRead = func() {
		report := workleasev1.LocalState{
			Header: wire.V1(), Attempt: req.Attempt, Version: running.Version + 1, Stage: workleasev1.Terminal,
			Terminal: &workleasev1.LocalTerminalV1{
				Header: wire.V1(), ExecutionRequestID: req.ExecutionRequestID, NativeTurnID: call.NativeTurnID,
				ReportRevision: 1, EndState: workleasev1.NoFinalAction, ObservedUsage: &workleasev1.Usage{},
			},
		}
		if err := f.store.ObserveAssistantState(t.Context(), req.Attempt, report, ""); err != nil {
			t.Fatal(err)
		}
	}
	call.CallID = "github-call-interrupted"
	out, err = acts.ExecuteCall(t.Context(), call)
	if err != nil || !out.MatchesCall(call) || out.GitHub != nil || out.Reason != "attempt_changed_during_github_read" || len(reader.calls) != 2 {
		t.Fatalf("read outlived its attempt: %+v %v", out, err)
	}
}
