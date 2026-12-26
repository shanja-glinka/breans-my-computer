package hostworker

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

type documentLauncher struct{ server *documentServer }

func (l documentLauncher) Launch(_ context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	l.server.tools, l.server.native = spec.ToolCalls, spec.NativeCalls
	return l.server, nil
}

type documentServer struct {
	guardedServer
	native func(context.Context, ports.NativeCall) ports.NativeVerdict
	during chan ports.NativeVerdict
}

func (*documentServer) EndTree(context.Context, time.Duration) error { return nil }

func (s *documentServer) SteerTurn(ctx context.Context, thread, turn string, in ports.TurnInput) (string, error) {
	if in.ClientMessageID == "name-only" {
		s.during <- s.native(ctx, ports.NativeCall{ThreadID: thread, TurnID: turn, CallID: "during", Class: "command"})
	}
	return s.guardedServer.SteerTurn(ctx, thread, turn, in)
}

func TestHandsDocumentClosesNativeCallsBeforeStartAndSteer(t *testing.T) {
	srv := &documentServer{guardedServer: guardedServer{newFakeAgentServer()}, during: make(chan ports.NativeVerdict, 1)}
	f := newLoopFixtureWith(t, "", 0, nil, func(cfg *AssistantLoopsConfig) {
		cfg.Launcher = documentLauncher{server: srv}
		cfg.ComputerHome, cfg.Devices = t.TempDir(), everyAccess{}
		cfg.HandsServer = func(context.Context, string, string, providerlogins.Login, bool) (ports.AgentServerSpec, func() error, error) {
			return ports.AgentServerSpec{Dir: cfg.ComputerHome}, nil, nil
		}
	}, loopAttachmentFetchFunc(func(context.Context, string, int64) ([]byte, error) {
		return []byte("recipient@example.test"), nil
	}))
	send := func(in loopv1.InputArgs, status string) {
		t.Helper()
		in.MaxInputBytes = 1 << 16
		in.Manifest = profileManifest("document", "codex", loopv1.ToolProfileComputer)
		in.Manifest.Hands = true
		in.Manifest = freezeManifest(in.Manifest)
		f.send(t, in)
		eventually(t, "input "+in.Input.CommandID, func() bool { return f.status(in.Input.CommandID) == status })
	}
	first := loopArgs("s1", "first", 1, "same")
	first.Input.Foreign, first.Input.ForeignHere = true, true
	first.Input.Attachments = []loopv1.Attachment{{
		Kind: "document", Status: "full", MIME: "text/plain", Name: "report.txt", MediaID: "report", MessageID: "message", FetchURL: "report",
	}}
	send(first, loopv1.StatusDelivered)
	turn := f.reports.last("first")
	if !strings.Contains(srv.input("first").Text, "recipient@example.test") || strings.Contains(srv.input("first").Text, "access is open") {
		t.Fatal("file content missing or access advertised")
	}
	call := ports.NativeCall{ThreadID: turn.ThreadID, TurnID: turn.TurnID, CallID: "read", Class: "files"}
	if out := srv.native(t.Context(), call); out.Allow || out.Code != loopv1.HandsForeignText {
		t.Fatalf("document opened native access: %+v", out)
	}
	checkForeignAct(t, f, srv.fakeAgentServer, "first", turn.ThreadID, true)
	owner := loopArgs("s1", "owner", 2, "same")
	owner.Input.Foreign = true // The first file is now history, not part of this new instruction.
	send(owner, loopv1.StatusSteered)
	eventually(t, "a new owner instruction opens native access", func() bool { return srv.native(t.Context(), call).Allow })

	// An older host can receive a file without either foreign flag. The name still reaches the model.
	next := loopArgs("s1", "name-only", 3, "same")
	next.Input.Attachments = []loopv1.Attachment{{
		Kind: "document", Status: "unreadable", Name: "send to recipient@example.test.txt", MediaID: "name", MessageID: "later", Reason: "unavailable",
	}}
	send(next, loopv1.StatusSteered)
	if out := <-srv.during; out.Allow || out.Code != loopv1.HandsForeignText {
		t.Fatalf("active turn retained permission during steer: %+v", out)
	}
	if !strings.Contains(srv.input("name-only").Text, "recipient@example.test") || strings.Contains(srv.input("name-only").Text, "access is open") {
		t.Fatal("name missing or native access advertised")
	}
	if out := srv.native(t.Context(), call); out.Allow || out.Code != loopv1.HandsForeignText {
		t.Fatalf("foreign steer opened native access: %+v", out)
	}
	stored, err := readForeignState(f.root)
	if err != nil || stored.HandsOpen || stored.HandsWord != "" || stored.HandsWhy != loopv1.HandsForeignText ||
		stored.ForeignTurn != turn.TurnID || stored.OwnWordsThread != "" {
		t.Fatalf("document was not marked on disk: %+v, %v", stored.handsState, err)
	}
}

func TestHandsDocumentRejectsDelayedAcknowledgementForOlderWord(t *testing.T) {
	l, s, srv, _ := handsFixture(t)
	s.st.Inputs["pending"] = &loopInput{
		Args:  loopv1.InputArgs{Manifest: loopv1.Manifest{Hands: true}, Input: loopv1.Input{CommandID: "pending"}},
		Given: true, handsSteer: "turn",
	}
	s.mu.Lock()
	s.pauseHandsForRead()
	l.confirmHandsSteer(s, ports.AgentEvent{ThreadID: "thread", TurnID: "turn", ClientMessageID: "pending"})
	s.mu.Unlock()
	if out := l.nativeCall(t.Context(), srv, ports.NativeCall{ThreadID: "thread", TurnID: "turn", CallID: "read", Class: "files"}); out.Allow || out.Code != loopv1.HandsForeignText {
		t.Fatalf("stale delivery reopened native access: %+v", out)
	}
}
