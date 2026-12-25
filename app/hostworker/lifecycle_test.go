package hostworker_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// TestLoopsJoinWaitsForStopAndNeverDeadlocks checks the order of a stop: a join that comes before the cancel waits, and
// the join after the cancel returns, because every loop ends on its context.
func TestLoopsJoinWaitsForStopAndNeverDeadlocks(t *testing.T) {
	t.Parallel()
	loops := hostworker.NewLoops(context.Background())
	ended := make(chan struct{}, 3)
	for range 3 {
		loops.Go(func(ctx context.Context) {
			<-ctx.Done()
			ended <- struct{}{}
		})
	}
	joined := make(chan struct{})
	go func() {
		loops.Join()
		close(joined)
	}()
	select {
	case <-joined:
		t.Fatal("join returned before any loop was stopped")
	case <-time.After(20 * time.Millisecond):
	}
	loops.Stop()
	waitFor(t, joined, "join after stop")
	if len(ended) != 3 {
		t.Fatalf("%d loops ended, want 3", len(ended))
	}
}

// TestLoopsStopCancelsASafeMomentThatAsksForTheEnd checks the shutdown order of a restart: a loop that asks the process to
// end returns before the join, the stop reaches the other loops, and the join completes (no loop waits for itself).
func TestLoopsStopCancelsASafeMomentThatAsksForTheEnd(t *testing.T) {
	t.Parallel()
	loops := hostworker.NewLoops(context.Background())
	asked := make(chan int, 1)
	var order []string
	loops.Go(func(context.Context) {
		finish := func(code int) { asked <- code }
		finish(hostworker.ExitRestart)
	})
	loops.Go(func(ctx context.Context) {
		<-ctx.Done()
		order = append(order, "cancelled")
	})
	code := <-asked
	loops.Stop()
	loops.Join()
	order = append(order, "joined")
	if code != hostworker.ExitRestart || len(order) != 2 || order[0] != "cancelled" || order[1] != "joined" {
		t.Fatalf("code=%d order=%v, want exit 75 with cancel before join", code, order)
	}
}

// TestConfirmWhenReadyNeedsReadyAndListener checks that a release is confirmed only once the worker is ready and the
// listener is bound, in either order, and never after the process started to end.
func TestConfirmWhenReadyNeedsReadyAndListener(t *testing.T) {
	t.Parallel()
	confirmed := make(chan struct{}, 4)
	confirm := func(context.Context) error {
		confirmed <- struct{}{}
		return nil
	}

	ready, listening := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- hostworker.ConfirmWhenReady(context.Background(), ready, listening, confirm) }()
	close(listening)
	expectNo(t, confirmed, "confirm before the worker is ready")
	close(ready)
	if err := <-done; err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if len(confirmed) != 1 {
		t.Fatalf("confirmed %d times, want once", len(confirmed))
	}
	<-confirmed

	ready2, listening2 := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done2 := make(chan error, 1)
	go func() { done2 <- hostworker.ConfirmWhenReady(ctx, ready2, listening2, confirm) }()
	close(ready2)
	expectNo(t, confirmed, "confirm before the listener is bound")
	cancel()
	if err := <-done2; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled before the listener: err = %v", err)
	}
	if len(confirmed) != 0 {
		t.Fatalf("confirmed after a cancel: %d", len(confirmed))
	}
}

// TestConfirmWhenReadyReturnsTheConfirmError checks that a failed confirmation is reported to the caller, which logs it and
// leaves the pending release for the shim to count.
func TestConfirmWhenReadyReturnsTheConfirmError(t *testing.T) {
	t.Parallel()
	ready, listening := make(chan struct{}), make(chan struct{})
	close(ready)
	close(listening)
	want := errors.New("cleanup failed")
	err := hostworker.ConfirmWhenReady(context.Background(), ready, listening, func(context.Context) error { return want })
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want the confirm error", err)
	}
}

// waitFor fails the test when ch is not closed in time.
func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s did not finish", what)
	}
}

// expectNo fails the test when a confirmation happened within a short time.
func expectNo(t *testing.T, confirmed <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-confirmed:
		t.Fatalf("%s", what)
	case <-time.After(20 * time.Millisecond):
	}
}
