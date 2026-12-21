package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// WorkFileCore is the work core of this computer as the inbound path of the files sees it (adapters/workapi.Client): it keeps the state
// of each file of a message in the journal of the work, which is where the turn reads it from, and the computer keeps the bytes.
type WorkFileCore interface {
	// PendingFiles lists the files the work core still waits for, oldest first.
	PendingFiles(ctx context.Context) ([]workv1.PendingFile, error)
	// SettleFile records the outcome of a file; commandID names the call, so a repeat answers the receipt of the first.
	SettleFile(ctx context.Context, workID, commandID, fileID string, delivered bool, reason string) error
}

// WorkFileInbox brings the files of the messages of the works of this computer into its file store (IMPL-071 П7, stage 4). The state of
// a file lives in the journal of the work core and the bytes in the store of this process, which only this process may open, so the
// process that holds the store is the one that drives the transfer: it asks the work core which files are pending, fetches each over
// the host route of Core, tells Core and then the work core. Nothing is kept in memory between passes: a pass that was cut (a restart,
// an unreachable Core) leaves the files pending in the journal, and the next pass receives them again, which costs nothing for a file
// the store already holds.
type WorkFileInbox struct {
	core     WorkFileCore
	transfer *WorkFileTransfer
	log      *slog.Logger
	// turn serializes the passes: the loop and the turn that waits for its files never receive the same file at the same time.
	turn chan struct{}
	// parked holds the outbound files that failed for good while Core could not be told; they are not uploaded again by this process.
	parkMu sync.Mutex
	parked map[string]struct{}
}

// NewWorkFileInbox wires the inbox; every argument is required.
func NewWorkFileInbox(core WorkFileCore, transfer *WorkFileTransfer, log *slog.Logger) (*WorkFileInbox, error) {
	if core == nil || transfer == nil || log == nil {
		return nil, errors.New("work file inbox needs a work core, a transfer and a logger")
	}
	return &WorkFileInbox{core: core, transfer: transfer, log: log, turn: make(chan struct{}, 1)}, nil
}

// Default pauses of the inbox between two passes.
const (
	// workInboxIdle is the pause when no file was pending: a message with files is taken within this time.
	workInboxIdle = 5 * time.Second
	// workInboxRetry is the pause after a pass that left a file for later.
	workInboxRetry = 20 * time.Second
)

// settleCommandID names the call that settles a file, so the same outcome repeated is one command.
func settleCommandID(fileID string, delivered bool) string {
	if delivered {
		return "file-" + fileID + "-delivered"
	}
	return "file-" + fileID + "-failed"
}

// Pass receives every pending file once and returns how many were settled and how many are left for the next pass.
func (i *WorkFileInbox) Pass(ctx context.Context) (settled, left int, err error) {
	return i.pass(ctx, "")
}

// DeliverWork implements [WorkFileDelivery]: it receives the pending files of the work workID in a pass of its own, after the pass that
// may be running, and returns the error of the pass; a file left for later is not one, and a ctx that ended is not one either.
func (i *WorkFileInbox) DeliverWork(ctx context.Context, workID string) error {
	_, _, err := i.pass(ctx, workID)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// pass receives the pending files of the work workID, of every work when it is empty.
func (i *WorkFileInbox) pass(ctx context.Context, workID string) (settled, left int, err error) {
	select {
	case i.turn <- struct{}{}:
		defer func() { <-i.turn }()
	case <-ctx.Done():
		return 0, 0, ctx.Err()
	}
	pending, err := i.core.PendingFiles(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, p := range pending {
		if workID != "" && p.WorkID != workID {
			continue
		}
		if ctx.Err() != nil {
			return settled, left, ctx.Err()
		}
		out := i.transfer.ReceiveInbound(ctx, []InboundFile{{ID: p.FileID, Bytes: p.Bytes, SHA256: p.SHA256}})
		o := out[0]
		if !o.Settled {
			left++
			i.log.WarnContext(ctx, "work file not received yet", slog.String("file", p.FileID), slog.Any("error", o.Err))
			continue
		}
		// Core knows the outcome now; the journal of the work follows. A failure here leaves the file pending, and the next pass
		// confirms again (an answer of Core to a repeat is no change) and settles.
		if err := i.core.SettleFile(ctx, p.WorkID, settleCommandID(p.FileID, o.Delivered), p.FileID, o.Delivered, o.Reason); err != nil {
			left++
			i.log.WarnContext(ctx, "work file not settled in the work core", slog.String("file", p.FileID), slog.Any("error", err))
			continue
		}
		settled++
	}
	return settled, left, nil
}

// Run passes at once, so a file that was pending when the program stopped is taken at its start, and then on a timer until ctx ends.
func (i *WorkFileInbox) Run(ctx context.Context) {
	for {
		pause := workInboxIdle
		settled, left, err := i.Pass(ctx)
		if out, ok := i.core.(WorkFileOutCore); ok && err == nil {
			// The files of the texts of agents go the other way: the same loop, the same core, the same pauses.
			s2, l2, err2 := i.PassOut(ctx, out)
			settled, left, err = settled+s2, left+l2, err2
		}
		switch {
		case err != nil && ctx.Err() == nil:
			// The work core may not be up yet, or is restarting: not a failure of the files.
			i.log.DebugContext(ctx, "work files not listed", slog.Any("error", err))
			pause = workInboxRetry
		case left > 0:
			pause = workInboxRetry
		case settled > 0:
			pause = time.Second
		}
		t := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// WorkFileSessions makes the copies of the files of a turn in its session. The store of the computer implements it beside
// [WorkFileStore] (adapters/hostfiles); a store that does not, gives the turn no copies and the agent reads by id.
type WorkFileSessions interface {
	// OpenSession pins the session directory dir of a turn: every copy is made relative to the pinned directory, without following
	// a link, within the budget of the turn.
	OpenSession(dir string) (WorkFileSession, error)
}

// WorkFileSession is the session of one turn.
type WorkFileSession interface {
	// Copy makes the copy of the stored file id named name, and returns its path relative to the session. A file that does not fit
	// the budget of the turn, or a destination the agent replaced, is an error and no copy.
	Copy(ctx context.Context, id, name string) (string, error)
	// CopyForRequest makes the copy at the request of the participant of the turn: when it does not fit the room left, the copies of
	// this turn opened longest ago are removed first, and a file larger than the whole budget is still an error.
	CopyForRequest(ctx context.Context, id, name string) (string, error)
	// Release removes the copies of the turn.
	Release() error
	// Close lets go of the pinned directory.
	Close() error
}
