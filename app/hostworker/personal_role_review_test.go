package hostworker

import (
	"context"
	"log/slog"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

type capturedRoleTools struct {
	call func(context.Context, ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error)
}

func (f *capturedRoleTools) StartPersonalRole(_ context.Context, _ []orchv1.PersonalRoleTool, call func(context.Context, ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error)) (ports.ToolSession, error) {
	f.call = call
	return plainSession{}, nil
}

type captureReviewTurn struct {
	ports.CLIExecutor
	run func(context.Context, ports.Turn)
}

func (c captureReviewTurn) Run(ctx context.Context, turn ports.Turn, _ chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.run(ctx, turn)
	return ports.TurnResult{RawText: "done"}, nil
}

func TestProtectedRoleProfileControlsComputerUse(t *testing.T) {
	for _, tt := range []struct {
		name, scope string
		helper      bool
		wantCUA     string
	}{
		{name: "ordinary Chat with role MCP", wantCUA: "desktop-command"},
		{name: "protected Chat fallback", scope: orchv1.CommandScopeProtected},
		{name: "observe-only fallback", scope: orchv1.CommandScopeObserveOnly},
		{name: "protected helper", helper: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := personalRoleEnvelope()
			env.Payload.PersonalRole.CommandScope = tt.scope
			env.Payload.PersonalRole.Tools[0].ImageOutputVersion = orchv1.PersonalRoleImageOutputVersionPNGBase64V1
			if tt.helper {
				env.Payload.LoopParent = &orchv1.LoopParent{TaskID: "parent", ActionKey: "thread:turn:call", CallID: "call"}
			}
			link := &personalRoleHostLinkStub{HostLink: &replayLink{}, personalRoleLinkStub: &personalRoleLinkStub{allowed: true}}
			w := New(link, Config{
				HostID: "owner-host", Personal: true, ComputerUseCommand: "desktop-command", Journal: &replayJournal{},
				PersonalRoleRunner: &personalRoleRunnerStub{}, PersonalRoleTools: &capturedRoleTools{},
			}, slog.New(slog.DiscardHandler))
			var turn ports.Turn
			w.execute(t.Context(), &attempt{w: w, env: env}, captureReviewTurn{run: func(_ context.Context, got ports.Turn) { turn = got }},
				ports.Turn{Workdir: t.TempDir()}, contextstate.Continuation{})
			if turn.PersonalRoleMCPAddress == "" || turn.ComputerUseCommand != tt.wantCUA {
				t.Fatalf("role MCP = %q, Computer Use = %q, want %q", turn.PersonalRoleMCPAddress, turn.ComputerUseCommand, tt.wantCUA)
			}
		})
	}
}

type dispatchTraceJournal struct {
	replayJournal
	trace string
}

func (j *dispatchTraceJournal) Begin(ctx context.Context, _ string, _ int64) (bool, error) {
	j.trace = traceParent(ctx)
	return false, nil
}

func TestWorkerHandleExtractsDispatchTrace(t *testing.T) {
	const taskTrace = "00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01"
	journal := &dispatchTraceJournal{}
	w := New(&replayLink{}, Config{Journal: journal}, slog.New(slog.DiscardHandler))
	w.Handle(t.Context(), ports.Envelope{AttemptID: "duplicate", Trace: taskTrace})
	if journal.trace != taskTrace {
		t.Fatalf("journal context trace = %q, want %q", journal.trace, taskTrace)
	}
}
