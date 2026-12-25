package hostworker

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

// LocalWriteGate serializes a protected native process's spawn, writes and
// reply channel. Revocation first bars a class of writes and then joins the
// physical operation that may already own the channel.
type LocalWriteGate struct {
	mu        sync.Mutex
	writer    chan struct{}
	newClosed bool
	allClosed bool
}

// NewLocalWriteGate builds the single writer for a newly allocated native process.
func NewLocalWriteGate() *LocalWriteGate {
	return &LocalWriteGate{writer: make(chan struct{}, 1)}
}

func (g *LocalWriteGate) acquire(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case g.writer <- struct{}{}:
		return nil
	}
}

// Run starts one deadline-bounded input or one registered tool reply. The
// native writer must return from its own synchronous write, with the exact
// number of bytes accepted by the descriptor.
func (g *LocalWriteGate) Run(ctx context.Context, toolReply bool, deadline time.Time, size int, write func(time.Time) (int, error)) (int, error) {
	if deadline.IsZero() || size < 1 || write == nil {
		return 0, errLocalStale
	}
	if err := g.acquire(ctx); err != nil {
		return 0, err
	}
	defer func() { <-g.writer }()
	if err := g.canWrite(ctx, toolReply, deadline); err != nil {
		return 0, err
	}
	n, err := write(deadline)
	if n == size {
		return n, err
	}
	if n != 0 {
		// The stream cannot safely carry a second frame after a partial one.
		g.mu.Lock()
		g.newClosed, g.allClosed = true, true
		g.mu.Unlock()
	}
	return n, errors.Join(err, io.ErrShortWrite)
}

// RunWorkSpawn includes native process creation in the same writer barrier as
// the prompt. Spawn itself must register or terminate the process before return.
func (g *LocalWriteGate) RunWorkSpawn(ctx context.Context, deadline time.Time, spawn func() error) error {
	if spawn == nil || deadline.IsZero() {
		return errLocalStale
	}
	if err := g.acquire(ctx); err != nil {
		return err
	}
	defer func() { <-g.writer }()
	if err := g.canWrite(ctx, false, deadline); err != nil {
		return err
	}
	return spawn()
}

func (g *LocalWriteGate) canWrite(ctx context.Context, toolReply bool, deadline time.Time) error {
	g.mu.Lock()
	closed := g.allClosed || g.newClosed && !toolReply
	g.mu.Unlock()
	if closed || !time.Now().Before(deadline) {
		return errLocalStale
	}
	return ctx.Err()
}

// Close blocks new inputs or all writes, joins the physical operation, and,
// when required, runs a concrete process-stop proof while the writer is held.
func (g *LocalWriteGate) Close(ctx context.Context, process bool, stop func() error) error {
	g.mu.Lock()
	g.newClosed = true
	g.allClosed = g.allClosed || process
	g.mu.Unlock()
	if err := g.acquire(ctx); err != nil {
		return err
	}
	defer func() { <-g.writer }()
	if process {
		if stop == nil {
			return errLocalUncertain
		}
		return stop()
	}
	return nil
}
