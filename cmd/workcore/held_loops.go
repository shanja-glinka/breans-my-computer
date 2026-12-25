package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workbridge"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// heldGrace is how much earlier than its full hold an empty answer may come and still count as held (IMPL-083 phase 2, design D4). An
// answer that comes sooner is a Core that does not hold the request, and the loop pauses instead of asking in a tight loop.
const heldGrace = time.Second

// runIdlePause is how long the runs wait waits before it looks at the open attempts again when there are none, and after a failed
// or unheld answer of Core.
const runIdlePause = time.Second

// pollCounter wraps the projector of the site commands and keeps how many commands the last poll leased (IMPL-083 phase 2, design D4): the
// command loop decides its next poll by that count.
type pollCounter struct {
	workstate.Projector
	leased int
}

// PollCommands leases the commands through the projector and keeps their count.
func (p *pollCounter) PollCommands(ctx context.Context, limit int) ([]workstate.SiteCommand, error) {
	cmds, err := p.Projector.PollCommands(ctx, limit)
	p.leased = len(cmds)
	return cmds, err
}

// commandPause returns how long the site command loop waits before its next poll (IMPL-083 phase 2, design D4): none after a non-empty
// answer or a held empty one, and the poll interval after a failure of Core or of a command, and after an empty answer that came
// sooner than hold minus grace.
func commandPause(leased int, failed bool, elapsed, hold, grace, poll time.Duration) time.Duration {
	switch {
	case failed:
		return poll
	case leased > 0:
		return 0
	case elapsed < hold-grace:
		return poll
	default:
		return 0
	}
}

// commandLoop applies the site commands until ctx ends (IMPL-083 phase 2, design D4). Each pass asks Core for the commands with a held
// wait of hold; it pauses for poll as commandPause says and asks again at once otherwise.
func commandLoop(ctx context.Context, site *workruntime.SiteCommands, polls *pollCounter, poll, hold time.Duration, clk ports.Clock, logger *slog.Logger) error {
	for {
		start := clk.Now()
		out, err := site.Execute(ctx, workbridgev1.MaxCommandsPerPoll)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("apply site commands: %w", err)
		}
		if out.Remote != nil {
			logger.WarnContext(ctx, "site commands: core call failed; the commands stay leased and are asked again",
				slog.String("error", out.Remote.Error()))
		}
		pause := commandPause(polls.leased, out.Remote != nil, clk.Now().Sub(start), hold, heldGrace, poll)
		if pause > 0 && !sleepCtx(ctx, pause) {
			return nil
		}
	}
}

// sleepCtx waits for d and reports false when ctx ends first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// openRuns reads pages of the open attempts whose run Core reported.
type openRuns interface {
	OpenRuns(ctx context.Context, after string, limit int) ([]worksqlite.OpenRun, error)
	RunChanges() <-chan struct{}
}

// runsWaiter is the held wait of this computer for a change of its runs.
type runsWaiter interface {
	WaitRuns(ctx context.Context, runs []workbridgev1.RunToken, waitMS int) ([]workbridgev1.RunToken, error)
}

// heldFanOut is how many pages of the open runs the runs wait holds at once: eight pages of MaxRunsPerWait runs cover the 512 open
// runs of the pilot profile (IMPL-083 phase 2, design fix C). A larger set rotates one page at a time, as before.
const heldFanOut = 8

// heldProbePause is the pause before the runs wait asks Core again after a refusal; only one page asks again (IMPL-083 phase 2, rollout).
const heldProbePause = 5 * time.Second

// heldRotateHold is how long one page is held while the set rotates across the pages.
const heldRotateHold = 250 * time.Millisecond

// heldHold is how long each page of the fan-out is held: the bound MaxWaitMS of a held wait.
const heldHold = time.Duration(workbridgev1.MaxWaitMS) * time.Millisecond

// heldRefresh bounds how long a closed attempt can stay in a fan-out page without another RunID write.
const heldRefresh = 5 * time.Second

// heldRunCoverage shares the fan-out's immutable snapshot of confirmed runs with the scheduler.
type heldRunCoverage struct {
	refs atomic.Pointer[map[workruntime.AttemptRef]struct{}]
}

func (c *heldRunCoverage) covers(ref workruntime.AttemptRef) bool {
	if c == nil {
		return false
	}
	if refs := c.refs.Load(); refs != nil {
		_, ok := (*refs)[ref]
		return ok
	}
	return false
}

// runRunsWait keeps the runs wait of this computer until ctx ends (IMPL-083 phase 2, design D6 and fix C). Up to heldFanOut pages of the
// open runs are held at once, each one request, and the answer of any page wakes the reconciliation at once; a larger set rotates
// one page at a time. A refused wait pauses, and then one page asks again; the other pages come back after its answer. The scheduler
// can supply a coverage snapshot to skip redundant safety reads of runs confirmed by the fan-out.
func runRunsWait(ctx context.Context, open openRuns, waits runsWaiter, wake chan<- workruntime.AttemptPoints, clk ports.Clock, logger *slog.Logger, coverage ...*heldRunCoverage) error {
	w := &runWatch{open: open, waits: waits, wake: wake, clk: clk, logger: logger, tokens: make(map[string]string)}
	if len(coverage) > 0 {
		w.coverage = coverage[0]
	}
	rotating := false
	for ctx.Err() == nil {
		var err error
		if rotating {
			rotating, err = w.rotate(ctx)
		} else {
			rotating, err = w.fanOut(ctx)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// runWatch is the state of the runs wait: the open runs of the last read, the token each run last answered with, and the channel that
// wakes the reconciliation.
type runWatch struct {
	open     openRuns
	waits    runsWaiter
	wake     chan<- workruntime.AttemptPoints
	clk      ports.Clock
	logger   *slog.Logger
	coverage *heldRunCoverage
	tokens   map[string]string
	unknown  map[string]time.Time
	probeAt  time.Time
	ids      []string
	refs     map[string][]workruntime.AttemptRef
}

// read subscribes to the run changes and then reads the watch set, so a change written meanwhile cannot be missed. The tokens of
// the runs that closed are dropped.
func (w *runWatch) read(ctx context.Context) (<-chan struct{}, error) {
	changes := w.open.RunChanges()
	ids, refs, err := readRunWatch(ctx, w.open)
	if err != nil {
		return changes, fmt.Errorf("read open runs for the wait: %w", err)
	}
	w.ids, w.refs = ids, refs
	for id := range w.tokens {
		if len(refs[id]) == 0 {
			delete(w.tokens, id)
		}
	}
	for id := range w.unknown {
		if len(refs[id]) == 0 {
			delete(w.unknown, id)
		}
	}
	return changes, nil
}

// pageBounds returns the positions in the watch set of page i.
func (w *runWatch) pageBounds(i int) (lo, hi int) {
	lo = i * workbridgev1.MaxRunsPerWait
	hi = min(lo+workbridgev1.MaxRunsPerWait, len(w.ids))
	return lo, hi
}

// pageOf returns the runs of the positions lo to hi with the token each one last answered with.
func (w *runWatch) pageOf(lo, hi int) []workbridgev1.RunToken {
	runs := make([]workbridgev1.RunToken, 0, hi-lo)
	for _, id := range w.ids[lo:hi] {
		runs = append(runs, workbridgev1.RunToken{RunID: id, Token: w.tokens[id]})
	}
	return runs
}

// emit submits a page and returns its publication acknowledgement, or nil if ctx ended first.
func (w *runWatch) emit(ctx context.Context, changed []workruntime.AttemptRef) <-chan struct{} {
	published := make(chan struct{})
	select {
	case w.wake <- workruntime.AttemptPoints{Refs: changed, Published: published}:
		return published
	case <-ctx.Done():
		return nil
	}
}

// pageCount returns how many pages of MaxRunsPerWait runs n runs make.
func pageCount(n int) int {
	return (n + workbridgev1.MaxRunsPerWait - 1) / workbridgev1.MaxRunsPerWait
}

// pageKey names the runs of a page: a page is asked again only when the runs in it change.
func (w *runWatch) pageKey(lo, hi int) string {
	var b strings.Builder
	for _, id := range w.ids[lo:hi] {
		b.WriteString(id)
		b.WriteByte(0)
		for _, ref := range w.refs[id] {
			b.WriteString(ref.ExecutionRequestID)
			b.WriteByte(0)
		}
		b.WriteByte(0)
	}
	return b.String()
}

// plan delays only runs that Core answered as unknown. The next known-only hold ends by their next probe.
func (w *runWatch) plan(lo, hi int, now time.Time, hold time.Duration) (runs []workbridgev1.RunToken, wait, pause time.Duration) {
	page := w.pageOf(lo, hi)
	runs = make([]workbridgev1.RunToken, 0, len(page))
	var probe time.Time
	for _, run := range page {
		due := w.unknown[run.RunID]
		if !due.After(now) {
			runs = append(runs, run)
		} else if probe.IsZero() || due.Before(probe) {
			probe = due
		}
	}
	if probe.IsZero() {
		return runs, hold, 0
	}
	if len(runs) != 0 {
		return runs, min(hold, max(time.Millisecond, probe.Sub(now))), 0
	}
	for _, run := range page {
		if !w.unknown[run.RunID].After(probe) {
			runs = append(runs, run)
		}
	}
	return runs, hold, probe.Sub(now)
}

// heldPage holds a page's request or waits for publication of its answer. gen identifies the current request and its acknowledgement.
type heldPage struct {
	key     string
	gen     uint64
	running bool
	covered bool
	cancel  context.CancelFunc
}

// pageDone carries a held answer or the acknowledgement of its publication.
type pageDone struct {
	index   int
	gen     uint64
	asked   []workbridgev1.RunToken
	reply   []workbridgev1.RunToken
	err     error
	elapsed time.Duration
	hold    time.Duration
	// published contains the newly acknowledged tokens, when the event is a publication acknowledgement.
	published []workbridgev1.RunToken
}

// heldFan holds the pages of the fan-out. The coordinator goroutine of [runWatch.fanOut] owns it; only the held requests run beside it.
type heldFan struct {
	w     *runWatch
	ctx   context.Context
	done  chan pageDone
	pages []*heldPage
	gen   uint64
}

// fanOut holds every page of the open runs until a change of the set moves the watch to the rotation, or until ctx ends. It returns
// true for the rotation, and false when ctx ends. A change keeps the pages whose runs did not change.
func (w *runWatch) fanOut(ctx context.Context) (bool, error) {
	changes, err := w.read(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return false, nil
		}
		return false, err
	}
	if pageCount(len(w.ids)) > heldFanOut {
		return true, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if w.coverage != nil {
		defer w.coverage.refs.Store(nil)
	}
	f := &heldFan{w: w, ctx: ctx, done: make(chan pageDone)}
	refresh := time.NewTicker(heldRefresh)
	defer refresh.Stop()
	f.sync()
	for {
		var idle <-chan time.Time
		var timer *time.Timer
		if len(w.ids) == 0 {
			timer = time.NewTimer(runIdlePause)
			idle = timer.C
		}
		var err error
		select {
		case <-ctx.Done():
			stopTimer(timer)
			return false, nil
		case <-changes:
			changes, err = w.read(ctx)
		case res := <-f.done:
			// RunID writes can race a held response. Refresh the binding before accepting a successful reply.
			if res.err == nil {
				select {
				case <-changes:
					changes, err = w.read(ctx)
					if err != nil || pageCount(len(w.ids)) > heldFanOut {
						break
					}
					f.sync()
				default:
				}
			}
			if err != nil || pageCount(len(w.ids)) > heldFanOut {
				break
			}
			f.answer(res)
		case <-refresh.C:
			changes, err = w.read(ctx)
		case <-idle:
			changes, err = w.read(ctx)
		}
		stopTimer(timer)
		if ctx.Err() != nil {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if pageCount(len(w.ids)) > heldFanOut {
			return true, nil
		}
		f.sync()
	}
}

// stopTimer stops t when it is set.
func stopTimer(t *time.Timer) {
	if t != nil {
		t.Stop()
	}
}

// sync makes the held pages match the watch set: a page whose runs did not change keeps its request, the others restart, and the
// pages beyond the set stop. While the wait is refused, one page probes Core and the others wait for its answer.
func (f *heldFan) sync() {
	n := pageCount(len(f.w.ids))
	for i := n; i < len(f.pages); i++ {
		f.stop(i)
	}
	if n < len(f.pages) {
		f.pages = f.pages[:n]
	}
	for len(f.pages) < n {
		f.pages = append(f.pages, &heldPage{})
	}
	for i := range n {
		lo, hi := f.w.pageBounds(i)
		p := f.pages[i]
		if p.running && p.key == f.w.pageKey(lo, hi) {
			continue
		}
		f.stop(i)
		if !f.w.probeAt.IsZero() {
			continue
		}
		f.start(i, 0)
	}
	if !f.w.probeAt.IsZero() && n > 0 && !f.anyRunning() {
		f.start(0, max(0, f.w.probeAt.Sub(f.w.clk.Now())))
	}
	f.publishCoverage()
}

// publishCoverage leaves unconfirmed runs, failed pages and the rotation to the safety pass.
func (f *heldFan) publishCoverage() {
	w := f.w
	if w.coverage == nil {
		return
	}
	refs := make(map[workruntime.AttemptRef]struct{})
	for i, p := range f.pages {
		if !p.covered || !p.running {
			continue
		}
		lo, hi := w.pageBounds(i)
		for _, id := range w.ids[lo:hi] {
			if w.tokens[id] == "" {
				continue
			}
			for _, ref := range w.refs[id] {
				refs[ref] = struct{}{}
			}
		}
	}
	w.coverage.refs.Store(&refs)
}

// anyRunning reports whether a held request runs.
func (f *heldFan) anyRunning() bool {
	for _, p := range f.pages {
		if p.running {
			return true
		}
	}
	return false
}

// start holds page i from the runs it has now, in a goroutine that waits pause first. The answer goes to the coordinator unless the
// coordinator has returned.
func (f *heldFan) start(i int, pause time.Duration) {
	lo, hi := f.w.pageBounds(i)
	runs, hold, wait := f.w.plan(lo, hi, f.w.clk.Now().Add(pause), heldHold)
	f.gen++
	p := f.pages[i]
	p.gen, p.key, p.running = f.gen, f.w.pageKey(lo, hi), true
	ctx, cancel := context.WithCancel(f.ctx)
	p.cancel = cancel
	gen, clk, waits := p.gen, f.w.clk, f.w.waits
	go func() {
		defer cancel()
		pause += wait
		if pause > 0 && !sleepCtx(ctx, pause) {
			return
		}
		started := clk.Now()
		reply, err := waits.WaitRuns(ctx, runs, int(hold.Milliseconds()))
		res := pageDone{index: i, gen: gen, asked: runs, reply: reply, err: err, elapsed: clk.Now().Sub(started), hold: hold}
		select {
		case f.done <- res:
		case <-f.ctx.Done():
		}
	}()
}

// stop cancels the held request of page i, when one runs.
func (f *heldFan) stop(i int) {
	p := f.pages[i]
	p.covered = false
	if p.running {
		p.cancel()
		p.running = false
	}
}

// awaitPublication keeps the current page paused while other pages can handle their replies.
func (f *heldFan) awaitPublication(index int, tokens []workbridgev1.RunToken, published <-chan struct{}) {
	p := f.pages[index]
	ctx, cancel := context.WithCancel(f.ctx)
	p.cancel, p.running, p.covered = cancel, true, false
	res := pageDone{index: index, gen: p.gen, published: tokens}
	go func() {
		defer cancel()
		select {
		case <-published:
		case <-ctx.Done():
			return
		}
		select {
		case f.done <- res:
		case <-ctx.Done():
		}
	}()
}

// answer applies one answer: its changed attempts wake the reconciliation, and then its page asks again after the pause its answer
// earns, or it is refused and the wait pauses to probe one page.
func (f *heldFan) answer(res pageDone) {
	w := f.w
	if res.index >= len(f.pages) {
		return
	}
	p := f.pages[res.index]
	if !p.running || p.gen != res.gen {
		return
	}
	p.running = false
	if res.published != nil {
		w.acceptTokens(res.published)
		p.covered = true
		f.start(res.index, 0)
		return
	}
	switch {
	case errors.Is(res.err, workbridge.ErrWaitUnsupported):
		if w.probeAt.IsZero() {
			w.logger.WarnContext(f.ctx, "runs wait: core refused the held wait; one page asks again in 5 s, the reconciliation ticks stay")
		}
		w.probeAt = w.clk.Now().Add(heldProbePause)
		for i := range f.pages {
			f.stop(i)
		}
		f.start(res.index, heldProbePause)
	case res.err != nil:
		p.covered = false
		w.logger.WarnContext(f.ctx, "runs wait: core call failed; asked again", slog.String("error", res.err.Error()))
		pause := runIdlePause
		if !w.probeAt.IsZero() {
			pause = heldProbePause
			w.probeAt = w.clk.Now().Add(pause)
		}
		f.start(res.index, pause)
	default:
		w.probeAt = time.Time{}
		changed, tokens, unknown := w.changedRunRefs(res.asked, res.reply)
		if len(changed) > 0 {
			if published := w.emit(f.ctx, changed); published != nil {
				f.awaitPublication(res.index, tokens, published)
			}
			return
		}
		var pause time.Duration
		p.covered = unknown || res.elapsed >= res.hold-min(heldGrace, res.hold/2)
		if !p.covered {
			// A fast empty answer can be a run unknown to Core. Avoid spinning on it while the other pages wait.
			pause = min(runIdlePause, res.hold) - min(res.elapsed, res.hold)
		}
		f.start(res.index, pause)
	}
}

// rotate watches one page at a time while the set is larger than heldFanOut pages: short holds rotate the watch across all open runs.
// It returns false when the set shrinks to the fan-out size or when ctx ends.
func (w *runWatch) rotate(ctx context.Context) (bool, error) {
	changes, err := w.read(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return false, nil
		}
		return false, err
	}
	var after string
	for ctx.Err() == nil {
		if pageCount(len(w.ids)) <= heldFanOut {
			return false, nil
		}
		if pause := w.probeAt.Sub(w.clk.Now()); pause > 0 {
			if pauseRunWait(ctx, changes, pause) {
				changes, err = w.read(ctx)
				if err != nil {
					if ctx.Err() != nil {
						return false, nil
					}
					return false, err
				}
			}
			continue
		}
		next := sort.Search(len(w.ids), func(i int) bool {
			return w.refs[w.ids[i]][0].ExecutionRequestID > after
		})
		if next == len(w.ids) {
			next = 0
		}
		last := min(next+workbridgev1.MaxRunsPerWait, len(w.ids))
		runs, hold, pause := w.plan(next, last, w.clk.Now(), heldRotateHold)
		// Advance even when a RunID write interrupts this hold. The ordered cursor survives inserts and removals.
		after = w.refs[w.ids[last-1]][0].ExecutionRequestID
		if pause > 0 {
			pauseRunWait(ctx, changes, pause)
		}
		started := w.clk.Now()
		reply, refresh, err := waitRunPage(ctx, changes, w.waits, runs, hold)
		if ctx.Err() != nil {
			return false, nil
		}
		switch {
		case errors.Is(err, workbridge.ErrWaitUnsupported):
			w.logger.WarnContext(ctx, "runs wait: core refused the held wait; one page asks again in 5 s")
			w.probeAt = w.clk.Now().Add(heldProbePause)
		case refresh:
		case err != nil:
			w.logger.WarnContext(ctx, "runs wait: core call failed; asked again", slog.String("error", err.Error()))
			if !w.probeAt.IsZero() {
				w.probeAt = w.clk.Now().Add(heldProbePause)
			} else {
				refresh = pauseRunWait(ctx, changes, runIdlePause)
			}
		default:
			w.probeAt = time.Time{}
			changed, tokens, unknown := w.changedRunRefs(runs, reply)
			if len(changed) != 0 {
				select {
				case <-w.emit(ctx, changed):
					w.acceptTokens(tokens)
				case <-ctx.Done():
					return false, nil
				}
			} else if elapsed := w.clk.Now().Sub(started); !unknown && elapsed < hold-min(heldGrace, hold/2) {
				// A fast empty answer can be a run unknown to Core. Avoid spinning on it while other pages wait.
				refresh = pauseRunWait(ctx, changes, min(runIdlePause, hold)-min(elapsed, hold))
			}
		}
		if refresh || last == len(w.ids) {
			changes, err = w.read(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return false, nil
				}
				return false, err
			}
		}
	}
	return false, nil
}

func readRunWatch(ctx context.Context, open openRuns) (ids []string, refs map[string][]workruntime.AttemptRef, err error) {
	const pageSize = workbridgev1.MaxRunsPerWait
	refs = make(map[string][]workruntime.AttemptRef)
	for after := ""; ; {
		page, err := open.OpenRuns(ctx, after, pageSize)
		if err != nil {
			return nil, nil, err
		}
		for _, run := range page {
			if len(refs[run.RunID]) == 0 {
				ids = append(ids, run.RunID)
			}
			refs[run.RunID] = append(refs[run.RunID], workruntime.AttemptRef{WorkID: run.WorkID, ExecutionRequestID: run.ExecutionRequestID})
		}
		if len(page) < pageSize {
			return ids, refs, nil
		}
		after = page[len(page)-1].ExecutionRequestID
	}
}

// currentOpenRun checks the binding in SQLite when a status response is about to be applied. The generated request ID
// is ASCII; its prefix starts the ordered read immediately before IDs that can match it.
func currentOpenRun(ctx context.Context, open openRuns, ref workruntime.AttemptRef) (bool, error) {
	if ref.ExecutionRequestID == "" {
		return false, nil
	}
	after := ref.ExecutionRequestID[:len(ref.ExecutionRequestID)-1]
	for {
		page, err := open.OpenRuns(ctx, after, workbridgev1.MaxRunsPerWait)
		if err != nil {
			return false, fmt.Errorf("check current run of %q: %w", ref.ExecutionRequestID, err)
		}
		for _, run := range page {
			if run.ExecutionRequestID >= ref.ExecutionRequestID {
				return run.ExecutionRequestID == ref.ExecutionRequestID && run.WorkID == ref.WorkID && run.RunID == ref.RunID, nil
			}
		}
		if len(page) < workbridgev1.MaxRunsPerWait {
			return false, nil
		}
		after = page[len(page)-1].ExecutionRequestID
	}
}

func waitRunPage(ctx context.Context, changes <-chan struct{}, waits runsWaiter, runs []workbridgev1.RunToken, hold time.Duration) ([]workbridgev1.RunToken, bool, error) {
	type result struct {
		tokens []workbridgev1.RunToken
		err    error
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	select {
	case <-changes:
		return nil, true, nil
	default:
	}
	done := make(chan result, 1)
	go func() {
		tokens, err := waits.WaitRuns(ctx, runs, int(hold.Milliseconds()))
		done <- result{tokens: tokens, err: err}
	}()
	select {
	case <-changes:
		cancel()
		res := <-done
		return nil, true, res.err
	case res := <-done:
		return res.tokens, false, res.err
	}
}

func (w *runWatch) changedRunRefs(asked, reply []workbridgev1.RunToken) (changed []workruntime.AttemptRef, tokens []workbridgev1.RunToken, unknown bool) {
	sent := make(map[string]string, len(asked))
	for _, run := range asked {
		sent[run.RunID] = run.Token
	}
	for _, run := range reply {
		prev, ok := sent[run.RunID]
		if !ok || len(w.refs[run.RunID]) == 0 || w.tokens[run.RunID] != prev {
			continue
		}
		delete(sent, run.RunID)
		if run.Token == "" {
			delete(w.tokens, run.RunID)
			if w.unknown == nil {
				w.unknown = make(map[string]time.Time)
			}
			w.unknown[run.RunID] = w.clk.Now().Add(runIdlePause)
			unknown = true
			continue
		}
		if run.Token != prev {
			delete(w.unknown, run.RunID)
			tokens = append(tokens, run)
			for _, ref := range w.refs[run.RunID] {
				ref.RunID = run.RunID
				ref.Baseline = prev == ""
				changed = append(changed, ref)
			}
		}
	}
	return changed, tokens, unknown
}

func (w *runWatch) acceptTokens(tokens []workbridgev1.RunToken) {
	for _, run := range tokens {
		w.tokens[run.RunID] = run.Token
	}
}

// pauseRunWait reports a watch-set refresh during the pause.
func pauseRunWait(ctx context.Context, changes <-chan struct{}, pause time.Duration) bool {
	timer := time.NewTimer(pause)
	defer timer.Stop()
	select {
	case <-changes:
		return true
	case <-ctx.Done():
	case <-timer.C:
	}
	return false
}

// runIDRecorder passes every executor call through and keeps the run that Core reports for the request (IMPL-083 phase 2, design D6), so
// the runs wait knows the run of each open attempt. A failure to keep it is logged: the run is a hint for the wait, and the next
// status call of the reconciliation keeps it again.
type runIDRecorder struct {
	workstate.Executor
	store  runIDStore
	logger *slog.Logger
}

// runIDStore keeps the run of an execution request; the local store implements it.
type runIDStore interface {
	RecordRunID(ctx context.Context, executionRequestID, runID string) error
}

// Start starts the attempt through the executor and keeps the run it reports.
func (r runIDRecorder) Start(ctx context.Context, req work.Outgoing) (workstate.ExecutionReport, error) {
	rep, err := r.Executor.Start(ctx, req)
	r.keep(ctx, req.ExecutionRequestID, rep, err)
	return rep, err
}

// Status asks the executor for the attempt and keeps the run it reports.
func (r runIDRecorder) Status(ctx context.Context, id string) (workstate.ExecutionReport, error) {
	rep, err := r.Executor.Status(ctx, id)
	r.keep(ctx, id, rep, err)
	return rep, err
}

// Cancel cancels the attempt through the executor and keeps the run it reports.
func (r runIDRecorder) Cancel(ctx context.Context, id string) (workstate.ExecutionReport, error) {
	rep, err := r.Executor.Cancel(ctx, id)
	r.keep(ctx, id, rep, err)
	return rep, err
}

// keep stores the run of a report that carries one.
func (r runIDRecorder) keep(ctx context.Context, id string, rep workstate.ExecutionReport, err error) {
	if err != nil || rep.ExecutionRequestID != id || rep.RunID == "" || !workruntime.ReconcileCallIsCurrent(ctx) {
		return
	}
	ref, _, _ := workruntime.ReconcileCall(ctx)
	if ref.RunID == rep.RunID {
		// The waiter read this binding from SQLite. Dispatch still validates it before applying the report.
		return
	}
	if ref.RunID != "" {
		if open, ok := r.store.(openRuns); ok {
			current, err := currentOpenRun(ctx, open, ref)
			if err != nil || !current {
				return
			}
		}
	}
	if !workruntime.ReconcileCallIsCurrent(ctx) {
		return
	}
	if e := r.store.RecordRunID(ctx, rep.ExecutionRequestID, rep.RunID); e != nil && ctx.Err() == nil {
		r.logger.WarnContext(ctx, "the run of an execution request was not kept; the next status call keeps it again",
			slog.String("execution_request", rep.ExecutionRequestID), slog.String("error", e.Error()))
	}
}
