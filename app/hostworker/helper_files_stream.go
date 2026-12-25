package hostworker

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// The one time budget of all the work with the files of one helper result: listing out, copying, packing and sending share it.
const (
	// helperFilesWithin is the budget when the turn names no time limit, and helperFilesAtMost bounds it whatever the turn names.
	helperFilesWithin = 2 * time.Minute
	helperFilesAtMost = 5 * time.Minute
	// helperResultReserve is what the budget leaves of the time of the turn for the result itself; a turn with little time left
	// leaves a third of it.
	helperResultReserve = 30 * time.Second
)

// helperSend streams one file of a helper result to Core: its ordinal in this run, its name, its bytes and their facts.
type helperSend func(ordinal int, name string, body *os.File, size int64, sha string) error

// HelperFileSender is the part of the transfer client that streams a file of a helper result (adapters/hostclient.WorkFiles).
type HelperFileSender interface {
	// SendHelperFile sends size bytes of body, whose sha256 is sha, as the file ordinal of the live turn attemptID under fence.
	SendHelperFile(ctx context.Context, attemptID string, fence int64, ordinal int, name string, body io.Reader, size int64, sha string) error
}

// errHelperStreamUnsupported reports a transfer whose client cannot stream the files of a helper.
var errHelperStreamUnsupported = errors.New("this computer cannot stream the files of a helper")

// SendHelper streams one file of a helper result, repeating a failure that may pass like the other transfers.
func (t *WorkFileTransfer) SendHelper(ctx context.Context, attemptID string, fence int64, ordinal int, name string, body io.ReadSeeker, size int64, sha string) error {
	sender, ok := t.client.(HelperFileSender)
	if !ok {
		return errHelperStreamUnsupported
	}
	return t.retrying(ctx, func() error {
		if _, err := body.Seek(0, io.SeekStart); err != nil {
			return err
		}
		return sender.SendHelperFile(ctx, attemptID, fence, ordinal, name, body, size, sha)
	})
}

// helperFilesDeadline is when the work with the files of a helper result has to stop, so that the result still leaves within the
// time of the turn; a zero turnDeadline is a turn without a limit.
func helperFilesDeadline(now, turnDeadline time.Time) time.Time {
	if turnDeadline.IsZero() {
		return now.Add(helperFilesWithin)
	}
	left := turnDeadline.Sub(now)
	left -= min(helperResultReserve, max(left, 0)/3)
	return now.Add(min(left, helperFilesAtMost))
}

// helperFileWork starts the work with the files of the helper turn env: work ends when the time for it does, or when the turn is
// cancelled or taken over. A turn of the Bridge (online) renews its lease from this moment until done is called, and send streams
// a file to Core within work; send is nil when this computer cannot stream.
func (w *Worker) helperFileWork(ctx context.Context, env ports.Envelope, turnDeadline time.Time, online bool) (work context.Context, send helperSend, done func()) {
	turnCtx, cancel := context.WithCancelCause(ctx)
	work, stopWork := context.WithDeadline(turnCtx, helperFilesDeadline(time.Now(), turnDeadline))
	stop := make(chan struct{})
	var beat sync.WaitGroup
	if online {
		beat.Go(func() { w.heartbeat(turnCtx, env, cancel, stop) })
		if w.cfg.WorkFiles != nil {
			if _, ok := w.cfg.WorkFiles.client.(HelperFileSender); ok {
				send = func(ordinal int, name string, body *os.File, size int64, sha string) error {
					return w.cfg.WorkFiles.SendHelper(work, env.AttemptID, env.Fence, ordinal, name, body, size, sha)
				}
			}
		}
	}
	return work, send, func() {
		close(stop)
		stopWork()
		cancel(nil) // before the wait: a renewal that hangs must not hold the result back
		beat.Wait()
	}
}
