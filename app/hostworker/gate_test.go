package hostworker_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// TestGateDrainWaitsForTheAdmittedWork checks that a drain returns only when the last ticket ends, and that the gate then
// refuses new work until it is opened.
func TestGateDrainWaitsForTheAdmittedWork(t *testing.T) {
	t.Parallel()
	g := hostworker.NewGate()
	turn, err := g.Enter("turn")
	if err != nil {
		t.Fatalf("enter: %v", err)
	}
	drained := make(chan error, 1)
	go func() { drained <- g.Drain(context.Background(), 5*time.Second) }()
	waitClosed(t, g)
	select {
	case err := <-drained:
		t.Fatalf("drain returned while work was admitted: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	turn.Leave()
	if err := <-drained; err != nil {
		t.Fatalf("drain after the last ticket: %v", err)
	}
	if _, err := g.Enter("turn"); !errors.Is(err, hostworker.ErrGateClosed) {
		t.Fatalf("enter on a drained gate = %v, want ErrGateClosed", err)
	}
	g.Open()
	if _, err := g.Enter("turn"); err != nil {
		t.Fatalf("enter after open: %v", err)
	}
}

// TestGateDrainTimeoutReopens checks that a drain that does not finish in time reopens the gate and interrupts nothing:
// the admitted work keeps its ticket.
func TestGateDrainTimeoutReopens(t *testing.T) {
	t.Parallel()
	g := hostworker.NewGate()
	turn, _ := g.Enter("turn")
	err := g.Drain(context.Background(), 10*time.Millisecond)
	if !errors.Is(err, hostworker.ErrDrainTimeout) {
		t.Fatalf("drain = %v, want ErrDrainTimeout", err)
	}
	if g.Closed() || g.Active() != 1 {
		t.Fatalf("after the timeout closed=%v active=%d, want open with the ticket still held", g.Closed(), g.Active())
	}
	turn.Leave()
	turn.Leave() // a second leave changes nothing
	if g.Active() != 0 {
		t.Fatalf("active after leave = %d", g.Active())
	}
}

// TestGateContinueIsAdmittedOnlyUnderAHeldTicket checks that work which belongs to admitted work passes a closed gate while
// that work runs, and that the same work is refused once nothing is held.
func TestGateContinueIsAdmittedOnlyUnderAHeldTicket(t *testing.T) {
	t.Parallel()
	g := hostworker.NewGate()
	claim, _ := g.Enter("command")
	child, err := g.Continue("command")
	if err != nil {
		t.Fatalf("continuation under a held ticket: %v", err)
	}
	go func() { _ = g.Drain(context.Background(), time.Second) }()
	waitClosed(t, g)
	tool, err := g.Continue("tool")
	if err != nil {
		t.Fatalf("continuation while the gate drains and work is held: %v", err)
	}
	if _, err := g.Enter("turn"); !errors.Is(err, hostworker.ErrGateClosed) {
		t.Fatalf("a new turn while draining = %v, want ErrGateClosed", err)
	}
	claim.Leave()
	child.Leave()
	tool.Leave()
	waitIdle(t, g)
	if _, err := g.Continue("tool"); !errors.Is(err, hostworker.ErrGateClosed) {
		t.Fatalf("a continuation with nothing held = %v, want ErrGateClosed", err)
	}
}

// TestGateRaceNeverAdmitsAfterDrain runs many admissions against one drain. When the drain returns nil no ticket is held,
// and every later admission is refused until the gate is opened. Run with -race.
func TestGateRaceNeverAdmitsAfterDrain(t *testing.T) {
	t.Parallel()
	for round := range 20 {
		g := hostworker.NewGate()
		var inside atomic.Int64
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for {
					ticket, err := g.Enter("turn")
					if err != nil {
						return
					}
					inside.Add(1)
					time.Sleep(time.Duration(round%3) * time.Microsecond)
					inside.Add(-1)
					ticket.Leave()
				}
			})
		}
		time.Sleep(time.Millisecond)
		if err := g.Drain(context.Background(), 5*time.Second); err != nil {
			t.Fatalf("round %d: drain: %v", round, err)
		}
		if n := inside.Load(); n != 0 {
			t.Fatalf("round %d: %d units of work inside a drained gate", round, n)
		}
		if g.Active() != 0 {
			t.Fatalf("round %d: active = %d after drain", round, g.Active())
		}
		wg.Wait()
	}
}

// TestNilGateAdmitsEverything checks that a host without the barrier needs no branch: every call succeeds.
func TestNilGateAdmitsEverything(t *testing.T) {
	t.Parallel()
	var g *hostworker.Gate
	ticket, err := g.Enter("turn")
	if err != nil {
		t.Fatalf("nil gate enter: %v", err)
	}
	ticket.Leave()
	if err := g.Drain(context.Background(), time.Second); err != nil || g.Closed() || g.Active() != 0 {
		t.Fatalf("nil gate drain: %v", err)
	}
	g.Open()
}

// waitClosed waits until the gate refuses new work, so that the test does not race its drain.
func waitClosed(t *testing.T, g *hostworker.Gate) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !g.Closed() {
		if time.Now().After(deadline) {
			t.Fatal("the gate did not close")
		}
		time.Sleep(time.Millisecond)
	}
}

// waitIdle waits until no ticket is held.
func waitIdle(t *testing.T, g *hostworker.Gate) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for g.Active() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d tickets still held", g.Active())
		}
		time.Sleep(time.Millisecond)
	}
}
