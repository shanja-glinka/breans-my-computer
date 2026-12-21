package hostworker

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// ExitRestart is the exit status that asks the shim to start the program again (IMPL-059 B15c). The shim treats it as a
// normal end: the next start runs the release that became current.
const ExitRestart = 75

// Loops are the goroutines that one process owns. Stop cancels all of them and Join waits for each one. A loop never
// waits for itself: the code that asks the process to end is a loop that returns before the join, or the main
// goroutine, never a member of the set it joins.
type Loops struct {
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewLoops returns an empty set whose context ends when parent ends or Stop is called.
func NewLoops(parent context.Context) *Loops {
	ctx, cancel := context.WithCancel(parent)
	return &Loops{ctx: ctx, cancel: cancel}
}

// Context returns the context that every loop of the set runs on.
func (l *Loops) Context() context.Context {
	return l.ctx
}

// Go starts f as one loop of the set. f receives the set's context.
func (l *Loops) Go(f func(ctx context.Context)) {
	l.wg.Go(func() { f(l.ctx) })
}

// Stop cancels the context of every loop; it does not wait.
func (l *Loops) Stop() {
	l.cancel()
}

// Join waits until every loop of the set has returned. It is called after Stop, in that order: a join before the cancel
// would wait for loops that have no reason to end.
func (l *Loops) Join() {
	l.wg.Wait()
}

// ConfirmWhenReady calls confirm once both events happened: the worker is ready (its journal is recovered and its main
// loop runs) and its health listener is bound (IMPL-059 B15c, B2). When ctx ends first, confirm is not called, so the
// pending release stays for the shim to count. The error of confirm is returned unchanged.
func ConfirmWhenReady(ctx context.Context, ready, listening <-chan struct{}, confirm func(context.Context) error) error {
	for _, event := range []<-chan struct{}{ready, listening} {
		select {
		case <-event:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return confirm(ctx)
}

// joinWithin waits until every group has finished, for at most d, and reports whether they all finished. A wait that runs out
// leaves the loops to end on their own; the caller logs it, so that a stop is never held forever (IMPL-059 B15c).
func joinWithin(d time.Duration, groups ...*sync.WaitGroup) bool {
	done := make(chan struct{})
	go func() {
		for _, g := range groups {
			g.Wait()
		}
		close(done)
	}()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// logIfRunning logs a loop failure unless the process is already ending, when the failure is a consequence of the stop.
func logIfRunning(ctx context.Context, log *slog.Logger, msg string, err error) {
	if ctx.Err() == nil && log != nil {
		log.WarnContext(ctx, msg, slog.Any("error", err))
	}
}
