package hostworker

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

const (
	fileChangeFast        = 2 * time.Second
	fileChangeSlow        = 15 * time.Second
	fileChangeFastWindow  = 10 * time.Minute
	fileChangeCallTimeout = 5 * time.Second
)

// FileChangeSink uses the enrolled computer's connection to send journal metadata and receive the owner's orders.
type FileChangeSink interface {
	SyncFileChanges(context.Context, orchv1.FileChangeSync) (orchv1.FileChangeAnswer, error)
}

// FileChangeJournal keeps the local orders and exposes metadata that is safe to sync.
type FileChangeJournal interface {
	Recover(context.Context) error
	Pending(context.Context) ([]orchv1.FileChange, []string, []orchv1.FileChangeResult, error)
	MarkShown(context.Context, ...string) error
	MarkResults(context.Context, ...orchv1.FileChangeResult) error
	Drop(context.Context, ...string) error
	Execute(context.Context, orchv1.FileChangeOrder) (orchv1.FileChangeResult, error)
}

// FileChanges delivers the local journal and takes the owner's orders one at a time.
type FileChanges struct {
	store FileChangeJournal
	sink  FileChangeSink
	log   *slog.Logger
	wake  chan struct{}
}

// NewFileChanges connects the private journal to the computer's signed link.
func NewFileChanges(store FileChangeJournal, sink FileChangeSink, log *slog.Logger) *FileChanges {
	if store == nil || sink == nil {
		return nil
	}
	return &FileChanges{store: store, sink: sink, log: log, wake: make(chan struct{}, 1)}
}

// Wake checks the journal again after a file-change command finishes.
func (c *FileChanges) Wake() {
	if c == nil {
		return
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Run recovers interrupted orders first and polls only when there is a set or an outcome to sync.
func (c *FileChanges) Run(ctx context.Context) {
	parts := make(map[string]int)
	fastUntil := time.Now().Add(fileChangeFastWindow)
	for recovering := true; ctx.Err() == nil; {
		if recovering {
			recovering = c.store.Recover(ctx) != nil
			if recovering {
				c.log.DebugContext(ctx, "file changes recovery is pending")
			}
		}
		active, ordered, retry := c.sync(ctx, parts)
		recovering = recovering || retry
		if ordered {
			fastUntil = time.Now().Add(fileChangeFastWindow)
		}
		pause := fileChangeSlow
		if time.Now().Before(fastUntil) {
			pause = fileChangeFast
		}
		var tick <-chan time.Time
		var timer *time.Timer
		if active || recovering {
			timer = time.NewTimer(pause)
			tick = timer.C
		}
		select {
		case <-ctx.Done():
		case <-tick:
		case <-c.wake:
			fastUntil = time.Now().Add(fileChangeFastWindow)
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (c *FileChanges) send(ctx context.Context, req orchv1.FileChangeSync) (orchv1.FileChangeAnswer, bool) {
	call, cancel := context.WithTimeout(ctx, fileChangeCallTimeout)
	defer cancel()
	out, err := c.sink.SyncFileChanges(call, req)
	if err != nil {
		c.log.DebugContext(ctx, "file changes sync failed")
	}
	return out, err == nil
}

// ReportWorking tells the server a permission window is about to be shown.
func (c *FileChanges) ReportWorking(ctx context.Context, result orchv1.FileChangeResult) {
	if result.State == orchv1.FileChangeWorking {
		c.report(ctx, result)
	}
}

func (c *FileChanges) report(ctx context.Context, result orchv1.FileChangeResult) bool {
	if result.Validate() != nil {
		return false
	}
	// The server repeats issued orders until their final result has been stored.
	_, ok := c.send(ctx, orchv1.FileChangeSync{Header: wire.V1(), Results: []orchv1.FileChangeResult{result}})
	return ok
}

func (c *FileChanges) sync(ctx context.Context, parts map[string]int) (active, ordered, retry bool) {
	shown, held, pending, err := c.store.Pending(ctx)
	if err != nil {
		c.log.DebugContext(ctx, "file changes journal could not be read")
		return true, false, false
	}
	req := c.syncRequest(ctx, shown, held, pending, parts)
	if len(req.Shown)+len(req.Held)+len(req.Results) == 0 {
		return false, false, false
	}
	out, ok := c.send(ctx, req)
	if !ok {
		return true, false, false
	}
	known := make(map[string]bool)
	for _, part := range req.Shown {
		parts[part.ID] = part.Part % part.Parts
		if slices.Contains(out.Known, part.ID) {
			known[part.ID] = true
		}
	}
	for id := range known {
		if c.store.MarkShown(ctx, id) != nil {
			c.log.DebugContext(ctx, "file changes acknowledgment could not be recorded")
			return true, false, false
		}
		delete(parts, id)
	}
	if len(req.Results) != 0 && c.store.MarkResults(ctx, req.Results...) != nil {
		c.log.DebugContext(ctx, "file change outcomes could not be acknowledged")
		return true, false, false
	}
	return c.processOrders(ctx, req, out, known, pending, parts)
}

func (c *FileChanges) processOrders(ctx context.Context, req orchv1.FileChangeSync, out orchv1.FileChangeAnswer, known map[string]bool, pending []orchv1.FileChangeResult, parts map[string]int) (active, ordered, retry bool) {
	offered := make(map[string]bool)
	for _, part := range req.Shown {
		offered[part.ID] = true
	}
	blocked := make(map[string]bool)
	for _, result := range pending {
		if !hasFileChangeResult(req.Results, result.ID, result.OrderID) {
			blocked[result.ID] = true
		}
	}
	for _, id := range out.Gone {
		if (offered[id] || slices.Contains(req.Held, id)) && !blocked[id] {
			if c.store.Drop(ctx, id) != nil {
				c.log.DebugContext(ctx, "file change removal could not be recorded")
			}
			delete(parts, id)
		}
	}
	for _, order := range out.Orders {
		if ctx.Err() != nil {
			break
		}
		if (!known[order.ID] && !slices.Contains(req.Held, order.ID)) || slices.Contains(out.Gone, order.ID) || blocked[order.ID] ||
			hasFileChangeResult(req.Results, order.ID, order.OrderID) {
			continue
		}
		result, err := c.store.Execute(ctx, order)
		if err != nil {
			c.log.DebugContext(ctx, "file change order is pending")
			return true, false, true
		}
		if c.report(ctx, result) && c.store.MarkResults(ctx, result) != nil {
			c.log.DebugContext(ctx, "file change outcome could not be acknowledged")
		}
		return true, true, false
	}
	return true, false, false
}

func hasFileChangeResult(results []orchv1.FileChangeResult, id, orderID string) bool {
	return slices.ContainsFunc(results, func(r orchv1.FileChangeResult) bool { return r.ID == id && r.OrderID == orderID })
}

func (c *FileChanges) syncRequest(ctx context.Context, shown []orchv1.FileChange, held []string, results []orchv1.FileChangeResult, next map[string]int) orchv1.FileChangeSync {
	req := orchv1.FileChangeSync{Header: wire.V1(), Held: held}
	// Retain progress only for sets still in the journal's current batch.
	for id := range next {
		if !slices.ContainsFunc(shown, func(x orchv1.FileChange) bool { return x.ID == id }) {
			delete(next, id)
		}
	}
	for _, change := range shown {
		room := orchv1.MaxFileChangeShown - len(req.Shown)
		if room == 0 {
			break
		}
		parts, err := change.Split()
		if err != nil || slices.ContainsFunc(parts, func(p orchv1.FileChange) bool { return p.Validate() != nil }) {
			c.log.DebugContext(ctx, "file change is outside the sync contract")
			continue
		}
		start := next[change.ID] % len(parts)
		req.Shown = append(req.Shown, parts[start:min(start+room, len(parts))]...)
	}
	for _, result := range results {
		if len(req.Results) == orchv1.MaxFileChangeResults {
			break
		}
		if result.Validate() != nil {
			c.log.DebugContext(ctx, "file change outcome is outside the sync contract")
			continue
		}
		req.Results = append(req.Results, result)
	}
	return req
}
