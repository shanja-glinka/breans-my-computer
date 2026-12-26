package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

type foreignStartLauncher struct {
	*keptCLI
	starts chan<- loopState
	root   string
}

func (l foreignStartLauncher) Launch(ctx context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	srv, err := l.keptCLI.Launch(ctx, spec)
	if err != nil {
		return nil, err
	}
	return foreignStartServer{keptServer: srv.(*keptServer), starts: l.starts, root: l.root}, nil
}

type foreignStartServer struct {
	*keptServer
	starts chan<- loopState
	root   string
}

func (s foreignStartServer) StartTurn(ctx context.Context, thread string, in ports.TurnInput) (string, error) {
	state, err := readForeignState(s.root)
	if err != nil {
		return "", err
	}
	s.starts <- state
	return s.keptServer.StartTurn(ctx, thread, in)
}

func readForeignState(root string) (loopState, error) {
	raw, err := os.ReadFile(filepath.Join(root, "loop-state", "s1.json"))
	if err != nil {
		return loopState{}, err
	}
	var st loopState
	err = json.Unmarshal(raw, &st)
	return st, err
}

func checkForeignAct(t *testing.T, f *loopFixture, srv *fakeAgentServer, cmd, thread string, now bool) {
	t.Helper()
	call := ports.ToolCall{
		ThreadID: thread, TurnID: f.reports.last(cmd).TurnID, CallID: "check-foreign",
		Tool: loopv1.ToolSay, Arguments: json.RawMessage(`{"text":"Checking turn scope."}`),
	}
	if out := srv.tools(t.Context(), call); !out.Success {
		t.Fatalf("the tool call was refused: %+v", out)
	}
	acts := f.link.all()
	checkForeignMarks(t, acts[len(acts)-1], true, now)
}

func checkForeignMarks(t *testing.T, req loopv1.ActRequest, before, now bool) {
	t.Helper()
	if req.ReadForeign == nil || *req.ReadForeign != before || req.ReadForeignNow == nil || *req.ReadForeignNow != now {
		t.Fatalf("the action carried session=%v and turn=%v, want %t and %t", req.ReadForeign, req.ReadForeignNow, before, now)
	}
}

func TestForeignBootstrapAndCatchUpAreMarkedBeforeStartAndAcrossRestart(t *testing.T) {
	root, cli := t.TempDir(), keptDir(t)
	starts := make(chan loopState, 4)
	start := func() *keptHost {
		return newKeptHost(t, root, cli, func(cfg *AssistantLoopsConfig) {
			cfg.Launcher = foreignStartLauncher{keptCLI: cli, starts: starts, root: root}
		})
	}
	h := start()
	var thread string
	for i, test := range []struct {
		catchUp string
		now     bool
	}{
		{now: true},
		{now: false},
		{catchUp: "Forwarded while away.", now: true},
		{now: false},
	} {
		if i == 3 {
			h.cancel()
			_ = h.loops.Close()
			h = start()
		}
		in := keptInput(t, int64(i+1))
		in.Input.Foreign, in.Input.CatchUp = true, test.catchUp
		sendProtectedClaim(t, h.loops, in, loopv1.CommandInputTools)
		eventually(t, "input delivered", func() bool { return h.status(in.HostCommandID) == loopv1.StatusDelivered })
		before := <-starts
		result := h.reports.last(in.HostCommandID)
		if i == 0 {
			thread = result.ThreadID
		}
		if result.ThreadID != thread || before.ActiveTurn != "" {
			t.Fatalf("start ran in %q with active turn %q, want %q without an active turn", result.ThreadID, before.ActiveTurn, thread)
		}
		pending := &loopSession{st: before}
		req, err := pending.toolRequest(ports.ToolCall{ThreadID: thread, TurnID: result.TurnID, Tool: loopv1.ToolSay}, []string{in.Input.CommandID})
		if err != nil {
			t.Fatal(err)
		}
		checkForeignMarks(t, req, true, test.now)
		srv := cli.last()
		checkForeignAct(t, h.loopFixture, srv.fakeAgentServer, in.HostCommandID, thread, test.now)
		srv.finish(thread, "")
		eventually(t, "turn ended", func() bool { return h.status(in.HostCommandID) == loopv1.StatusDone })
	}
}

func TestForeignBootstrapIsMarkedWhenMissingThreadRetries(t *testing.T) {
	for _, written := range []bool{false, true} {
		name := "before the protected write"
		if written {
			name = "after the protected write"
		}
		t.Run(name, func(t *testing.T) {
			f := newLoopFixture(t, "", 0, nil)
			f.send(t, loopArgs("s1", "c1", 1, "same"))
			eventually(t, "first input delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
			srv := f.launcher.last()
			srv.mu.Lock()
			srv.missing, srv.missingAnswers = "thread-1", written
			srv.mu.Unlock()
			srv.finish("thread-1", "")
			eventually(t, "first turn ended", func() bool { return f.status("c1") == loopv1.StatusDone })

			in := loopArgs("s1", "c2", 2, "same")
			in.Input.Bootstrap, in.Input.Foreign = "Forwarded earlier.", true
			f.send(t, in)
			eventually(t, "input delivered to a new thread", func() bool {
				return f.reports.last("c2").ThreadID == "thread-2" && f.status("c2") == loopv1.StatusDelivered
			})
			srv = f.launcher.last()
			if text := srv.input("c2").Text; !strings.Contains(text, in.Input.Bootstrap) {
				t.Fatalf("new thread received %q", text)
			}
			checkForeignAct(t, f, srv, "c2", "thread-2", true)
		})
	}
}

func TestForeignBootstrapIsMarkedWhenTurnMovesToAnotherLogin(t *testing.T) {
	f := newLiveLoginFixture(t)
	f.launcher.distinct = true
	in := loopArgs("s1", "c1", 1, "same")
	in.Input.Bootstrap, in.Input.Foreign = "Forwarded earlier.", true
	f.send(t, in)
	eventually(t, "first login received the input", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	first := f.launcher.last()
	failTurn(first, threadOf(first), ports.ErrorKindRateLimit)
	eventually(t, "second login received the input", func() bool {
		second := f.launcher.last()
		return second != first && second.input("c1").ClientMessageID == "c1"
	})
	second := f.launcher.last()
	if !strings.Contains(second.input("c1").Text, in.Input.Bootstrap) {
		t.Fatal("the input did not reach a new thread with its recap")
	}
	s := f.loops.sessionSnapshot()[0]
	eventually(t, "second delivery is bound to the turn", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		input := s.st.Inputs["c1"]
		return input != nil && input.LoginRetries == 1 && input.Status == loopv1.StatusDelivered && !input.unreported()
	})
	checkForeignAct(t, f.loopFixture, second, "c1", f.reports.last("c1").ThreadID, true)
}

func TestForeignToolReadIsKeptBeforeReturningTheText(t *testing.T) {
	loops, _, _ := cardLoops(t, t.TempDir())
	if err := os.MkdirAll(loops.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	loops.cfg.Link = &fakeBarrier{}
	s := &loopSession{key: "s1", st: loopState{
		Key: "s1", ConversationID: "conv", AgentID: "agent", ThreadID: "thread",
		ActiveTurn: "second", ForeignTurn: "first", TurnInputs: []string{"c"},
		Inputs: map[string]*loopInput{"c": {Status: loopv1.StatusDelivered}},
	}}
	s.st.Inputs["c"].Args.Manifest.Tools = []loopv1.ManifestTool{{Name: loopv1.ToolReadAttachment}}
	loops.threads[s.st.ThreadID] = s
	call := ports.ToolCall{
		Tool: loopv1.ToolReadAttachment, ThreadID: "thread", TurnID: "second", CallID: "attachment-text",
		Arguments: json.RawMessage(`{"messageId":"m","mediaId":"media","revision":1}`),
	}
	loops.syncState = func(*os.File) error { return errors.New("disk unavailable") }
	if out := loops.toolCall(t.Context(), call); out.Success || strings.Contains(out.Text, call.CallID) {
		t.Fatalf("an unsaved read exposed text: %+v", out)
	}
	loops.syncState = (*os.File).Sync
	if out := loops.toolCall(t.Context(), call); !out.Success || !strings.Contains(out.Text, call.CallID) {
		t.Fatalf("the saved read did not return its text: %+v", out)
	}
	st, err := readForeignState(loops.cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	if st.ForeignTurn != "second" {
		t.Fatalf("second foreign turn was not saved: %q", st.ForeignTurn)
	}
}

func TestForeignNowCoversSearchBeforeItsEventAndOpaqueAPISearch(t *testing.T) {
	s := &loopSession{st: loopState{ThreadID: "a", OwnWordsThread: "a", Inputs: map[string]*loopInput{
		"c": {Args: loopv1.InputArgs{Manifest: loopv1.Manifest{Executor: wire.KeyProviderGemini}}},
	}}}
	call := ports.ToolCall{ThreadID: "a", TurnID: "t", Tool: loopv1.ToolSay}
	check := func(before, now bool) {
		t.Helper()
		req, err := s.toolRequest(call, []string{"c"})
		if err != nil {
			t.Fatal(err)
		}
		checkForeignMarks(t, req, before, now)
	}
	check(false, false)
	s.st.Inputs["c"].Args.Manifest.WebSearch = true
	check(false, true)
	s.st.Inputs["c"].Args.Manifest.Executor = loopExecutorCodex
	call.Searched, call.SearchedNow = true, true
	check(true, true)
	call.SearchedNow = false
	check(true, false)
}
