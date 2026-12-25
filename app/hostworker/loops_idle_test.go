package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// perSessionServers makes a fixture of a system host whose protected servers close after idle.
func perSessionServers(idle time.Duration) func(*AssistantLoopsConfig) {
	return func(cfg *AssistantLoopsConfig) {
		cfg.ServerPerSession, cfg.ProtectedIdle = true, idle
		cfg.SessionServer = func(context.Context, string, string) (ports.AgentServerSpec, func() error, error) {
			return ports.AgentServerSpec{Bin: "/bin/codex"}, nil, nil
		}
	}
}

func (f *fakeAgentServer) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func nextProtectedClaim(t *testing.T) loopv1.InputArgs {
	t.Helper()
	b := protectedClaim(t, "inbox-b", 8)
	b.Input.Seq, b.Input.CommandID, b.Input.Bootstrap = 2, "message-b", "recap of the conversation"
	return b
}

func TestIdleProtectedServerClosesAndTheNextInputOpensANewThreadWithTheRecap(t *testing.T) {
	f := newLoopFixtureWith(t, "", 0, nil, perSessionServers(20*time.Millisecond))
	a := protectedClaim(t, "inbox-a", 7)
	sendProtectedClaim(t, f.loops, a, loopv1.CommandInputTools)
	eventually(t, "A delivered", func() bool { return f.status(a.HostCommandID) == loopv1.StatusDelivered })
	first := f.launcher.last()
	time.Sleep(2 * loopTick)
	if first.isClosed() {
		t.Fatal("the server was closed under a running turn")
	}
	first.finish("thread-1", "done")
	eventually(t, "the idle server is closed", first.isClosed)
	if got := f.status(a.HostCommandID); got != loopv1.StatusDone {
		t.Fatalf("A ended as %q", got)
	}
	b := nextProtectedClaim(t)
	sendProtectedClaim(t, f.loops, b, loopv1.CommandInputTools)
	eventually(t, "B delivered", func() bool { return f.status(b.HostCommandID) == loopv1.StatusDelivered })
	second := f.launcher.last()
	if second == first || second.turnCount() != 1 || !strings.Contains(second.input(b.Input.CommandID).Text, "recap of the conversation") {
		t.Fatalf("B did not open a new thread with its recap: %v", second.history())
	}
}

func TestIdleProtectedServerWaitsForTheConfirmedReport(t *testing.T) {
	f := newLoopFixtureWith(t, "", 0, nil, perSessionServers(20*time.Millisecond))
	f.reports.rejectFinal = true
	a := protectedClaim(t, "inbox-a", 7)
	sendProtectedClaim(t, f.loops, a, loopv1.CommandInputTools)
	eventually(t, "A delivered", func() bool { return f.status(a.HostCommandID) == loopv1.StatusDelivered })
	srv := f.launcher.last()
	srv.finish("thread-1", "done")
	eventually(t, "the end is reported", func() bool { return f.status(a.HostCommandID) == loopv1.StatusDone })
	time.Sleep(3 * loopTick)
	if srv.isClosed() {
		t.Fatal("the server was closed before the report was confirmed")
	}
	f.reports.mu.Lock()
	f.reports.rejectFinal = false
	f.reports.mu.Unlock()
	eventually(t, "the server is closed after the report", srv.isClosed)
}

// slowCloser holds Close until the test lets it go.
type slowCloser struct {
	guardedServer
	entered, release chan struct{}
	once             *sync.Once
}

func (s slowCloser) Close() error {
	s.once.Do(func() { close(s.entered); <-s.release })
	return s.guardedServer.Close()
}

type slowCloseLauncher struct {
	*fakeServerLauncher
	entered, release chan struct{}
	once             sync.Once
}

func (l *slowCloseLauncher) Launch(ctx context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	srv, err := l.fakeServerLauncher.Launch(ctx, spec)
	if err != nil {
		return nil, err
	}
	return slowCloser{guardedServer: srv.(guardedServer), entered: l.entered, release: l.release, once: &l.once}, nil
}

func TestInputThatArrivesDuringTheIdleCloseGoesToANewServerOnce(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	f := newLoopFixtureWith(t, "", 0, nil, func(cfg *AssistantLoopsConfig) {
		perSessionServers(20 * time.Millisecond)(cfg)
		cfg.Launcher = &slowCloseLauncher{fakeServerLauncher: cfg.Launcher.(*fakeServerLauncher), entered: entered, release: release}
	})
	a := protectedClaim(t, "inbox-a", 7)
	sendProtectedClaim(t, f.loops, a, loopv1.CommandInputTools)
	eventually(t, "A delivered", func() bool { return f.status(a.HostCommandID) == loopv1.StatusDelivered })
	first := f.launcher.last()
	first.finish("thread-1", "done")
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the idle server was not closed")
	}
	b := nextProtectedClaim(t)
	sendProtectedClaim(t, f.loops, b, loopv1.CommandInputTools)
	close(release)
	eventually(t, "B delivered", func() bool { return f.status(b.HostCommandID) == loopv1.StatusDelivered })
	if second := f.launcher.last(); second == first || first.turnCount() != 1 || second.turnCount() != 1 {
		t.Fatalf("turns of the closed server %d, of the new one %d", first.turnCount(), second.turnCount())
	}
}

// failedCloser returns an error from Close; ended tells whether the process went all the same.
type failedCloser struct {
	guardedServer
	ended bool
}

func (s failedCloser) Close() error {
	if s.ended {
		_ = s.guardedServer.Close()
	}
	return errors.New("clean-up failed")
}

// A session never keeps a server whose process is gone, and never drops one that still runs.
func TestCloseIdleDropsTheServerOnlyWhenItsProcessEnded(t *testing.T) {
	for name, ended := range map[string]bool{"only the clean-up failed": true, "the process still runs": false} {
		t.Run(name, func(t *testing.T) {
			l := NewAssistantLoops(AssistantLoopsConfig{Root: t.TempDir(), ServerPerSession: true, ProtectedIdle: time.Minute, Log: slog.New(slog.DiscardHandler)})
			l.ctx = t.Context()
			s := &loopSession{key: "s", st: loopState{Protected: true, Inputs: map[string]*loopInput{}}, idleSince: time.Now().Add(-time.Hour)}
			s.server = &loopServer{srv: failedCloser{guardedServer: guardedServer{newFakeAgentServer()}, ended: ended}}
			l.closeIdle(s)
			if (s.server == nil) != ended {
				t.Fatalf("the session keeps a server: %v; its process ended: %v", s.server != nil, ended)
			}
		})
	}
}

// The events of a server may end before its process does; what the process uses is released only after it.
func TestServerGoneReleasesOnlyAfterTheProcessEnded(t *testing.T) {
	l := NewAssistantLoops(AssistantLoopsConfig{Root: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	fake, released := newFakeAgentServer(), make(chan struct{})
	srv := &loopServer{srv: guardedServer{fake}, gone: make(chan struct{}), release: func() error { close(released); return nil }}
	go l.serverGone(srv)
	select {
	case <-released:
		t.Fatal("released while the process still ran")
	case <-time.After(50 * time.Millisecond):
	}
	_ = fake.Close()
	select {
	case <-srv.gone:
		<-released
	case <-time.After(5 * time.Second):
		t.Fatal("the end of the process released nothing")
	}
}

// Every state in which a protected session still owes something keeps its server, whatever time has passed.
func TestCloseIdleKeepsAProtectedServerThatStillOwesSomething(t *testing.T) {
	done := func(edit func(*loopInput)) func(*loopSession) {
		return func(s *loopSession) {
			in := &loopInput{Status: loopv1.StatusDone, Reported: loopv1.StatusDone, Given: true}
			edit(in)
			s.st.Inputs["a"] = in
		}
	}
	for name, c := range map[string]struct {
		edit   func(*loopSession)
		idle   time.Duration
		closed bool
	}{
		"nothing owed":           {edit: func(*loopSession) {}, idle: 2 * time.Hour, closed: true},
		"not idle long enough":   {edit: func(*loopSession) {}, idle: 2*time.Hour - time.Second},
		"a running turn":         {edit: func(s *loopSession) { s.st.ActiveTurn = "turn" }, idle: 3 * time.Hour},
		"a recovered live turn":  {edit: func(s *loopSession) { s.st.RecoveredLive = true }, idle: 3 * time.Hour},
		"an unapplied event":     {edit: func(s *loopSession) { s.events = []loopEvent{{}} }, idle: 3 * time.Hour},
		"a queued input":         {edit: done(func(in *loopInput) { in.Status, in.Given = loopv1.StatusQueued, false }), idle: 3 * time.Hour},
		"an unconfirmed report":  {edit: done(func(in *loopInput) { in.Reported = "" }), idle: 3 * time.Hour},
		"an unconfirmed write":   {edit: done(func(in *loopInput) { in.Writes = []loopWrite{{}} }), idle: 3 * time.Hour},
		"an end not yet on disk": {edit: done(func(in *loopInput) { in.unsaved = true }), idle: 3 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 12, 22, 20, 0, 0, 0, time.UTC)
			l := NewAssistantLoops(AssistantLoopsConfig{
				Root: t.TempDir(), ServerPerSession: true, ServerIdle: 10 * time.Minute, ProtectedIdle: 2 * time.Hour,
				Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler),
			})
			srv := newFakeAgentServer()
			s := &loopSession{key: "s", st: loopState{Protected: true, Inputs: map[string]*loopInput{}}, server: &loopServer{srv: guardedServer{srv}}, idleSince: now.Add(-c.idle)}
			c.edit(s)
			l.closeIdle(s)
			if srv.isClosed() != c.closed || (s.server == nil) != c.closed {
				t.Fatalf("closed %v, session keeps a server %v; want closed %v", srv.isClosed(), s.server != nil, c.closed)
			}
		})
	}
}
