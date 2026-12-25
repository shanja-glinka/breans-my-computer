package hostworker

import (
	"context"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

type testScreen struct{}

func (testScreen) ScreenAction(ctx context.Context, action, _ string) (string, error) {
	if action == "click" && personalupdate.DesktopLeaseFrom(ctx) == nil {
		return "", personalupdate.ErrDesktopLease
	}
	return action, nil
}

func TestScreenOwnerLease(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := &hostAttach{id: "id", key: "k", control: true, viewer: &screenViewer{generation: 2, cancel: cancel, requests: make(chan ws1.Frame, 2)}}
	m := &WorkSessions{screen: testScreen{}, out: make(chan ws1.Frame, 2), attaches: map[string]*hostAttach{"id": a}, writers: map[string]int64{"k": 2}}
	done := make(chan struct{})
	go func() { defer close(done); m.serveScreen(ctx, a) }()
	check := func(action, status, data string) {
		t.Helper()
		m.screenRequest(ws1.Frame{AttachID: "id", WriterGeneration: 2, Action: action})
		select {
		case out := <-m.out:
			if out.Status != status || out.Data != data {
				t.Fatalf("%s: %v", action, out)
			}
		case <-time.After(time.Second):
			t.Fatal("no reply")
		}
	}
	check("capture", "watch", "capture")
	check("click", "denied", "")
	check("manual", "manual", "")
	check("click", "manual", "click")
	check("agent", "agent", "")
	check("click", "denied", "")
	m.observeWriter("k", 3)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stale writer retained display")
	}
}

func TestScreenViewCannotTypeOrAttachToShell(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m := &WorkSessions{screen: testScreen{}, out: make(chan ws1.Frame, 8), attaches: map[string]*hostAttach{}, writers: map[string]int64{"k": 2}}
	a := &hostAttach{id: "id", key: "k", viewer: &screenViewer{generation: 2, cancel: cancel, requests: make(chan ws1.Frame, 2)}}
	m.attaches[a.id] = a
	for _, action := range []string{"manual", "remote", "click", "key"} {
		m.screenRequest(ws1.Frame{AttachID: "id", WriterGeneration: 2, Action: action})
	}
	if len(a.viewer.requests) != 0 {
		t.Fatal("view-only attach accepted a mutation")
	}
	m.screenRequest(ws1.Frame{AttachID: "id", WriterGeneration: 2, Action: "capture"})
	if len(a.viewer.requests) != 1 {
		t.Fatal("no preview")
	}
	m.frame(ctx, ws1.Frame{Type: ws1.FrameResize, AttachID: a.id, Cols: 120, Rows: 40})
	m.frame(ctx, ws1.Frame{Type: ws1.FrameInput, AttachID: a.id, Data: "x", WriterGeneration: 2})
	if reply := <-m.out; reply.Status != ws1.InputRejected {
		t.Fatal(reply)
	}
	a.close()
	if ctx.Err() == nil {
		t.Fatal("viewer retained after closing")
	}
}

func TestScreenLiveComputerWithoutPTY(t *testing.T) {
	const key = "0123456789abcdef"
	for _, alive := range []bool{false, true} {
		runtime := &leftoverRuntime{live: []orch.LiveWorkSession{{Key: key, Alive: alive}}}
		m := &WorkSessions{cfg: WorkSessionsConfig{Runtime: runtime, OwnLogin: true, Gate: NewGate()}, screen: testScreen{}, devices: everyAccess{}, keys: map[string]*keyState{key: {Key: key, ConversationID: "c1"}}, out: make(chan ws1.Frame, 8), attaches: map[string]*hostAttach{}, writers: map[string]int64{}}
		get := func() ws1.Frame {
			t.Helper()
			select {
			case f := <-m.out:
				return f
			case <-time.After(2 * time.Second):
				t.Fatal("missing host reply")
			}
			return ws1.Frame{}
		}
		m.frame(t.Context(), ws1.Frame{Type: ws1.FrameOpen, Screen: true, AttachID: "watch", Key: key, Cols: 100, Rows: 32})
		first := get()
		if !alive {
			if first.Type != ws1.FrameClosed {
				t.Fatal(first)
			}
		} else {
			if first.Type != ws1.FrameOpened {
				t.Fatal(first)
			}
			request := ws1.Frame{Type: ws1.FrameScreen, AttachID: "watch", Action: "capture"}
			m.frame(t.Context(), request)
			if reply := get(); reply.Status != "watch" || reply.Data != "capture" {
				t.Fatal(reply)
			}
			m.cfg.Gate.Seal()
			m.frame(t.Context(), request)
			if reply := get(); reply.Status != "unavailable" || reply.Data != "" {
				t.Fatal(reply)
			}
		}
		m.frame(t.Context(), ws1.Frame{Type: ws1.FrameClosed, AttachID: "watch"})
		m.tracked.Wait()
	}
}

func TestScreenFailure(t *testing.T) {
	if screenFailure(clisupport.ErrNoDesktopSession) != "no_session" || screenFailure(clisupport.ErrDesktopRuntime) != "incompatible_runtime" || screenFailure(context.Canceled) != "" {
		t.Fatal("unexpected screen diagnostics")
	}
}
