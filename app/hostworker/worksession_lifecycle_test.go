package hostworker_test

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// sessionRuntime is the runtime of a test host: a fixed list of live sessions and start tasks, and counters of what was
// asked of it. Its other methods are nil and must not be called.
type sessionRuntime struct {
	ports.WorkSessionRuntime
	live      []orch.LiveWorkSession
	pending   map[string]time.Time
	readiness ports.InputReadiness
	delivered atomic.Int64
	pollings  atomic.Int64
	// block, when set, holds every Pending call until it is closed; entered reports the first call.
	block   chan struct{}
	entered chan struct{}
	mu      sync.Mutex
}

func (r *sessionRuntime) Pending(context.Context) (map[string]time.Time, error) {
	r.pollings.Add(1)
	if r.block != nil {
		select {
		case r.entered <- struct{}{}:
		default:
		}
		<-r.block
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]time.Time, len(r.pending))
	maps.Copy(out, r.pending)
	return out, nil
}

func (r *sessionRuntime) List(context.Context) ([]orch.LiveWorkSession, error) {
	return r.live, nil
}

func (r *sessionRuntime) Readiness(context.Context, string) (ports.InputReadiness, error) {
	return r.readiness, nil
}

func (r *sessionRuntime) Deliver(context.Context, string) error {
	r.delivered.Add(1)
	return nil
}

func (r *sessionRuntime) DropPending(string) {}

// noLink is a terminal link that is never reachable; the sessions run their loops without it.
type noLink struct{}

func (noLink) Dial(context.Context) (ports.TerminalConn, error) {
	return nil, errors.New("no terminal link in this test")
}

// nopLauncher is a launcher that is never asked for a start in these tests.
type nopLauncher struct{ ports.InteractiveLauncher }

// newSessions builds the work sessions of a test host on the runtime.
func newSessions(t *testing.T, rt ports.WorkSessionRuntime, gate *hostworker.Gate) *hostworker.WorkSessions {
	t.Helper()
	ws, err := hostworker.NewWorkSessions(hostworker.WorkSessionsConfig{
		Runtime: rt, Launcher: nopLauncher{}, Link: noLink{}, Root: t.TempDir(),
		Backoff: 2 * time.Millisecond, InputTimeout: time.Hour, QuestionGrace: time.Hour, Gate: gate,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("new work sessions: %v", err)
	}
	return ws
}

// TestWorkSessionsRunReturnsOnlyAfterItsLoopsStop checks that Run waits for the loops it started: a loop that is still in
// the runtime keeps Run from returning, and Run returns once that loop has stopped.
func TestWorkSessionsRunReturnsOnlyAfterItsLoopsStop(t *testing.T) {
	t.Parallel()
	rt := &sessionRuntime{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	ws := newSessions(t, rt, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		ws.Run(ctx)
		close(done)
	}()
	select {
	case <-rt.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no loop reached the runtime")
	}
	cancel()
	select {
	case <-done:
		t.Fatal("Run returned while a loop was still inside the runtime")
	case <-time.After(100 * time.Millisecond):
	}
	close(rt.block)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its loops stopped")
	}
}

// TestWorkSessionsStartTaskWaitsForTheGate checks that a start task is typed only under a gate ticket: while the gate is
// drained the task stays pending and is typed once the gate opens.
func TestWorkSessionsStartTaskWaitsForTheGate(t *testing.T) {
	t.Parallel()
	gate := hostworker.NewGate()
	if err := gate.Drain(context.Background(), time.Second); err != nil {
		t.Fatalf("drain of an idle gate: %v", err)
	}
	rt := &sessionRuntime{pending: map[string]time.Time{"k": time.Now()}, readiness: ports.InputReady}
	ws := newSessions(t, rt, gate)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		ws.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for rt.pollings.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatal("the delivery loop did not run")
		}
		time.Sleep(time.Millisecond)
	}
	if n := rt.delivered.Load(); n != 0 {
		t.Fatalf("%d start tasks typed while the gate was drained", n)
	}
	gate.Open()
	for rt.delivered.Load() == 0 {
		if time.Now().After(deadline.Add(5 * time.Second)) {
			t.Fatal("the start task was not typed after the gate opened")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
}

// TestWorkSessionsIdleNeedsNoPendingStartTask checks the idleness proof: a live session with a start task awaiting delivery is
// not idle, and a host with no session and no task is.
func TestWorkSessionsIdleNeedsNoPendingStartTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	busy := newSessions(t, &sessionRuntime{
		live: []orch.LiveWorkSession{{Key: "k"}}, pending: map[string]time.Time{"k": time.Now()}, readiness: ports.InputReady,
	}, nil)
	if idle, known := busy.Idle(ctx); idle || !known {
		t.Fatalf("a start task awaiting delivery: idle=%v known=%v", idle, known)
	}
	quiet := newSessions(t, &sessionRuntime{}, nil)
	if idle, known := quiet.Idle(ctx); !idle || !known {
		t.Fatalf("a host without sessions: idle=%v known=%v", idle, known)
	}
	var none *hostworker.WorkSessions
	if idle, known := none.Idle(ctx); !idle || !known {
		t.Fatalf("a nil host: idle=%v known=%v", idle, known)
	}
}
