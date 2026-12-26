package hostworker

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// systemShares records the thread directories a system host readies before a thread starts (PrepareWorkDir): the launcher's share of
// the agent group (IMPL-083 F01). A stale basis must ready none.
type systemShares struct {
	mu   sync.Mutex
	dirs []string
}

// share records one readied thread directory.
func (s *systemShares) share(dir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dirs = append(s.dirs, dir)
	return nil
}

// prepared returns the thread directories readied so far.
func (s *systemShares) prepared() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.dirs...)
}

// startSystemProtectedLoops starts the loops with the configuration a system host gives its assistant sessions (IMPL-083 F01): one agent
// server per session, thread directories in the session tree and the share before a thread starts.
func startSystemProtectedLoops(t *testing.T, root string, barrier *fakeBarrier, srv guardedServer, report *loopReports, shares *systemShares) *AssistantLoops {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	loops := NewAssistantLoops(AssistantLoopsConfig{
		Launcher: guardedLauncher{server: srv}, Link: barrier, Report: report.report, Root: root,
		ServerPerSession: true, System: true,
		SessionServer: func(context.Context, string, string) (ports.AgentServerSpec, func() error, error) {
			return ports.AgentServerSpec{}, nil, nil
		},
		WorkDir: func(principal, key string) string {
			return filepath.Join(root, "sessions", principal, "loop-cwd", key)
		},
		PrepareWorkDir: shares.share,
		WriteFence:     func(string) bool { return true },
		Log:            slog.New(slog.DiscardHandler),
	})
	if err := loops.Start(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = loops.Close() })
	return loops
}

// TestASystemSessionStaleBasisWithdrawsBeforeTheShareAndTheTurn: an input of a system host whose basis changed is not given: no thread
// directory is readied, the session tree is not created and no turn starts (IMPL-084 phase 1b-A, F11, IMPL-084 phase 4-SHW).
func TestASystemSessionStaleBasisWithdrawsBeforeTheShareAndTheTurn(t *testing.T) {
	root := t.TempDir()
	barrier := &fakeBarrier{ttl: 1000, basisRefusal: loopv1.ReasonStaleBasis}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	shares := &systemShares{}
	loops := startSystemProtectedLoops(t, root, barrier, server, reports, shares)
	a := protectedClaim(t, "inbox-system-stale", 7)
	sendProtectedClaim(t, loops, a, loopv1.CommandInputTools)
	eventually(t, "input withdrawn for a changed basis", func() bool {
		got := reports.last(a.HostCommandID)
		return got.Status == loopv1.StatusUndelivered && got.Reason == loopv1.FallbackBasisChanged
	})
	if turns := server.turnCount(); turns != 0 {
		t.Fatalf("a stale input started %d turns", turns)
	}
	if dirs := shares.prepared(); len(dirs) != 0 {
		t.Fatalf("a stale input readied thread directories %v", dirs)
	}
	if _, err := os.Stat(filepath.Join(root, "sessions")); !os.IsNotExist(err) {
		t.Fatalf("a stale input created the session tree: %v", err)
	}
	barrier.muWrite.Lock()
	checks := len(barrier.basisChecks)
	barrier.muWrite.Unlock()
	if checks == 0 {
		t.Fatal("the basis was not checked before the input was given")
	}
}

// TestASystemSessionCurrentBasisSharesThenSends is the control of the stale case: a current basis readies its thread directory once and
// delivers the input.
func TestASystemSessionCurrentBasisSharesThenSends(t *testing.T) {
	barrier := &fakeBarrier{ttl: 1000}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	shares := &systemShares{}
	loops := startSystemProtectedLoops(t, t.TempDir(), barrier, server, reports, shares)
	a := protectedClaim(t, "inbox-system-current", 7)
	sendProtectedClaim(t, loops, a, loopv1.CommandInputTools)
	eventually(t, "current input delivered", func() bool { return reports.last(a.HostCommandID).Status == loopv1.StatusDelivered })
	if dirs := shares.prepared(); len(dirs) != 1 {
		t.Fatalf("a current input readied %d thread directories, want 1", len(dirs))
	}
	if turns := server.turnCount(); turns != 1 {
		t.Fatalf("current input started %d turns", turns)
	}
}

// TestASystemSessionRefusesThePersonalComputerTools: a system host serves no personal computer's tools. A catalogue without them refuses
// a call to them before anything is sent. A catalogue with the computer's tools still reaches no Telegram client on a system host, since
// cmd/hostworker does not attach one there (D-92 item 8, IMPL-084 phase 4-SHW).
func TestASystemSessionRefusesThePersonalComputerTools(t *testing.T) {
	for _, tt := range []struct {
		name    string
		profile string
		tool    string
		text    string
	}{
		{name: "computer helper, text catalogue", profile: loopv1.ToolProfileText, tool: loopv1.ToolComputerTask, text: "This tool is unavailable in this turn."},
		{name: "telegram read, text catalogue", profile: loopv1.ToolProfileText, tool: loopv1.ToolTelegramStatus, text: "This tool is unavailable in this turn."},
		{name: "telegram write, text catalogue", profile: loopv1.ToolProfileText, tool: loopv1.ToolTelegramSend, text: "This tool is unavailable in this turn."},
		{name: "computer helper, computer catalogue", profile: loopv1.ToolProfileComputer, tool: loopv1.ToolComputerTask, text: "This tool is unavailable in this turn."},
		{name: "telegram read, computer catalogue", profile: loopv1.ToolProfileComputer, tool: loopv1.ToolTelegramStatus, text: "This tool is unavailable in this turn."},
		{name: "telegram write, computer catalogue", profile: loopv1.ToolProfileComputer, tool: loopv1.ToolTelegramSend, text: "This tool is unavailable in this turn."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			barrier := &fakeBarrier{ttl: 1000}
			server := guardedServer{newFakeAgentServer()}
			reports := &loopReports{by: map[string][]loopv1.InputResult{}}
			loops := startSystemProtectedLoops(t, t.TempDir(), barrier, server, reports, &systemShares{})
			a := protectedClaim(t, "inbox-system-tools", 1)
			a.Manifest = profileManifest(a.Manifest.SystemPrompt, a.Manifest.Executor, tt.profile)
			sendProtectedClaim(t, loops, a, loopv1.CommandInputTools)
			eventually(t, "delivered", func() bool { return reports.last(a.HostCommandID).Status == loopv1.StatusDelivered })
			active := reports.last(a.HostCommandID)
			got := loops.toolCall(t.Context(), ports.ToolCall{Tool: tt.tool, ThreadID: active.ThreadID, TurnID: active.TurnID, CallID: "call", Arguments: json.RawMessage("{}")})
			if got.Success || !strings.Contains(got.Text, tt.text) {
				t.Fatalf("%s: %+v", tt.name, got)
			}
			if acts := barrier.all(); len(acts) != 0 {
				t.Fatalf("%s reached Messenger: %d acts", tt.name, len(acts))
			}
		})
	}
}

// TestTheBreansToolPassesItsArgumentsOn: the operations of the tool live on the server, so an operation this program has never heard of
// reaches it, and a turn whose catalogue has no such tool sends nothing.
func TestTheBreansToolPassesItsArgumentsOn(t *testing.T) {
	const args = `{"op":"something_new","value":"x"}`
	for _, offered := range []bool{true, false} {
		barrier := &fakeBarrier{ttl: 1000}
		server := guardedServer{newFakeAgentServer()}
		reports := &loopReports{by: map[string][]loopv1.InputResult{}}
		loops := startSystemProtectedLoops(t, t.TempDir(), barrier, server, reports, &systemShares{})
		a := protectedClaim(t, "inbox-system-breans", 1)
		a.Manifest = profileManifest(a.Manifest.SystemPrompt, a.Manifest.Executor, loopv1.ToolProfileText)
		if offered {
			a.Manifest.Tools = append(a.Manifest.Tools, loopv1.ManifestTool{
				Name: loopv1.ToolBreans, SchemaVersion: "1", Description: "Change Breans.", InputSchema: json.RawMessage(`{"type":"object"}`),
			})
			a.Manifest = freezeManifest(a.Manifest)
		}
		sendProtectedClaim(t, loops, a, loopv1.CommandInputTools)
		eventually(t, "delivered", func() bool { return reports.last(a.HostCommandID).Status == loopv1.StatusDelivered })
		active := reports.last(a.HostCommandID)
		got := loops.toolCall(t.Context(), ports.ToolCall{Tool: loopv1.ToolBreans, ThreadID: active.ThreadID, TurnID: active.TurnID, CallID: "call", Arguments: json.RawMessage(args)})
		acts := barrier.all()
		if !offered {
			if got.Success || len(acts) != 0 {
				t.Fatalf("a turn without the tool: %+v, %d acts", got, len(acts))
			}
			continue
		}
		if len(acts) != 1 || acts[0].Tool != loopv1.ToolBreans || string(acts[0].Arguments) != args {
			t.Fatalf("the call did not reach the server as it was: %+v, %+v", got, acts)
		}
	}
}
