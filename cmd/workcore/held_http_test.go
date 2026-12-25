package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workbridge"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// f2Token is the token of a run at version v.
func f2Token(v int) string { return fmt.Sprintf("v%d", v) }

// f2Core is the Orchestrator of the held path, served by httptest and reached through machinehttp. A commit moves a run to its next token
// and wakes the held waits, which answer the changed runs at once. It records, for each commit, when the held wait first answered the new
// token and when the first status call after it arrived, so a test can time the notification and the queue.
type f2Core struct {
	srv *httptest.Server

	mu          sync.Mutex
	version     map[string]int           // run ID -> version of its token
	status      map[string]string        // execution request -> status Core reports
	runOf       map[string]string        // execution request -> run ID
	cancelDelay map[string]time.Duration // execution request -> delay of its cancel answers
	cancelling  map[string]int
	cancelStart chan string
	statusCalls map[string]int       // execution request -> status calls received
	commitAt    map[string]time.Time // run ID -> time of its last commit
	notifyAt    map[string]time.Time // run ID -> first held answer after its last commit
	statusAt    map[string]time.Time // run ID -> first status call after its last commit
	notify      chan struct{}        // closed and replaced on every commit and on every change of refusal
	refuse      bool                 // the held wait answers 404, as a Core before phase 2 does
	statusDelay time.Duration
	waitPoll    time.Duration
	readAtStart bool // the status reads the state before its delay, so an answer can be older than a commit made during the delay

	waits atomic.Int64

	arrivals  []time.Time // arrival of every held wait, under mu
	refusedAt time.Time   // when the refusal of the wait started, under mu
}

// newF2Core starts the fake Orchestrator and closes it at the end of the test.
func newF2Core(t *testing.T) *f2Core {
	t.Helper()
	c := &f2Core{
		version: map[string]int{}, status: map[string]string{}, runOf: map[string]string{},
		cancelDelay: map[string]time.Duration{}, statusCalls: map[string]int{}, cancelling: map[string]int{}, cancelStart: make(chan string, 64),
		commitAt: map[string]time.Time{}, notifyAt: map[string]time.Time{}, statusAt: map[string]time.Time{},
		notify: make(chan struct{}),
	}
	c.srv = httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(c.srv.Close)
	return c
}

// register makes a request known to Core: its run starts at version one, and its status is running.
func (c *f2Core) register(execID, runID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.runOf[execID] = runID
	c.status[execID] = workbridgev1.StatusRunning
	c.version[runID] = 1
}

// commit records the status of a request, moves its run to the next token and wakes the held waits.
func (c *f2Core) commit(execID, status string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	run := c.runOf[execID]
	c.status[execID] = status
	c.version[run]++
	c.commitAt[run] = time.Now()
	delete(c.notifyAt, run)
	delete(c.statusAt, run)
	c.wakeLocked()
}

// wakeLocked wakes every held wait; the caller holds mu.
func (c *f2Core) wakeLocked() {
	close(c.notify)
	c.notify = make(chan struct{})
}

// setRefuse makes the held waits answer 404 (true), as a Core before phase 2 does, or hold again (false).
func (c *f2Core) setRefuse(refuse bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refuse = refuse
	if refuse {
		c.refusedAt = time.Now()
	}
	c.wakeLocked()
}

// firstWaitAfterRefusal returns how long after the refusal began the next held wait arrived, or zero when none arrived.
func (c *f2Core) firstWaitAfterRefusal() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, at := range c.arrivals {
		if at.After(c.refusedAt) {
			return at.Sub(c.refusedAt)
		}
	}
	return 0
}

// setStatusDelay sets how long a status answer takes from its arrival.
func (c *f2Core) setStatusDelay(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.statusDelay = d
}

// setReadAtStart chooses whether a status answer reads the state before its delay (true) or after it.
func (c *f2Core) setReadAtStart(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readAtStart = v
}

// setCancelDelay sets how long the cancel answers of one request take.
func (c *f2Core) setCancelDelay(execID string, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancelDelay[execID] = d
}

func (c *f2Core) cancelOverlaps(ids map[string]bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range ids {
		if c.cancelling[id] > 0 {
			return true
		}
	}
	return false
}

// statusCallsOf returns how many status calls of one request arrived.
func (c *f2Core) statusCallsOf(execID string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.statusCalls[execID]
}

// timesOf returns the commit, the first held answer and the first status call of one request after its last commit.
func (c *f2Core) timesOf(execID string) (commit, notify, status time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	run := c.runOf[execID]
	return c.commitAt[run], c.notifyAt[run], c.statusAt[run]
}

// serve routes the held wait, the status and the cancel of the host route class.
func (c *f2Core) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/work:runs:wait"):
		c.waits.Add(1)
		c.serveWait(w, r)
	case strings.HasSuffix(r.URL.Path, "/work:status"):
		c.serveStatus(w, r, false)
	case strings.HasSuffix(r.URL.Path, "/work:cancel"):
		c.serveStatus(w, r, true)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// serveWait answers the runs whose token differs from the one the request carries, or an empty token, at once. Otherwise it holds the
// request until a commit, the wait ends, or the refusal starts.
func (c *f2Core) serveWait(w http.ResponseWriter, r *http.Request) {
	var req workbridgev1.HostRunsWaitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	c.arrivals = append(c.arrivals, time.Now())
	poll := c.waitPoll
	c.mu.Unlock()
	timer := time.NewTimer(time.Duration(req.WaitMS) * time.Millisecond)
	defer timer.Stop()
	var polls <-chan time.Time
	if poll > 0 {
		tick := time.NewTicker(poll)
		defer tick.Stop()
		polls = tick.C
	}
	for {
		c.mu.Lock()
		if c.refuse {
			c.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var changed []workbridgev1.RunToken
		now := time.Now()
		for _, run := range req.Runs {
			v, known := c.version[run.RunID]
			if !known {
				changed = append(changed, workbridgev1.RunToken{RunID: run.RunID})
				continue
			}
			if tok := f2Token(v); run.Token == "" || run.Token != tok {
				changed = append(changed, workbridgev1.RunToken{RunID: run.RunID, Token: tok})
				if _, seen := c.notifyAt[run.RunID]; !seen && !c.commitAt[run.RunID].IsZero() {
					c.notifyAt[run.RunID] = now
				}
			}
		}
		notify := c.notify
		if polls != nil {
			notify = nil
		}
		if len(changed) > 0 {
			c.mu.Unlock()
			machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RunsWaitResponse{Header: wire.V1(), Runs: changed})
			return
		}
		c.mu.Unlock()
		select {
		case <-notify:
		case <-polls:
		case <-timer.C:
			machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RunsWaitResponse{Header: wire.V1()})
			return
		case <-r.Context().Done():
			return
		}
	}
}

// readStatus returns the status Core holds for a request at this moment; a status call (count) is counted by this read, so a call that
// counted has seen every commit before it.
func (c *f2Core) readStatus(id string, count bool) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.status[id]
	if count {
		c.statusCalls[id]++
	}
	return st
}

// serveStatus answers a status or cancel of one request after its delay. The status is read before the delay when readAtStart is set.
func (c *f2Core) serveStatus(w http.ResponseWriter, r *http.Request, cancel bool) {
	var req workbridgev1.HostRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	id := req.ExecutionRequestID
	started := time.Now()
	c.mu.Lock()
	delay := c.statusDelay
	if cancel {
		delay = c.cancelDelay[id]
		c.cancelling[id]++
	}
	readAtStart := c.readAtStart
	c.mu.Unlock()
	if cancel {
		defer func() {
			c.mu.Lock()
			c.cancelling[id]--
			c.mu.Unlock()
		}()
		if delay > 0 {
			select {
			case c.cancelStart <- id:
			default:
			}
		}
	}
	st := ""
	if readAtStart {
		st = c.readStatus(id, !cancel)
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if !readAtStart {
		st = c.readStatus(id, !cancel)
	}
	c.mu.Lock()
	run := c.runOf[id]
	if !cancel && st == workbridgev1.StatusSucceeded && c.statusAt[run].IsZero() {
		c.statusAt[run] = started
	}
	c.mu.Unlock()
	rep := workbridgev1.Report{Header: wire.V1(), ExecutionRequestID: id, Status: st, RunID: run}
	if st == workbridgev1.StatusSucceeded {
		rep.Result = "done"
	}
	machinehttp.WriteJSON(w, http.StatusOK, rep)
}

// f2Counting counts the calls of the fast pool: a status or cancel with a deadline is a fast call, and a call without one is long. It keeps
// how long each kind took and how many fast calls ended by their deadline.
type f2Counting struct {
	workstate.Executor
	mu           sync.Mutex
	fast         int
	maxFast      int
	safety       int
	maxSafety    int
	assigned     map[string]time.Time
	applied      map[string]time.Time
	pointWaitACK map[string]bool
	pointPairs   []workruntime.DispatchTiming
	callCounts   map[int]int
	fastDur      []time.Duration
	fastTimeouts int
	longDur      []time.Duration
}

// Status counts the call and asks the bridge.
func (c *f2Counting) Status(ctx context.Context, id string) (workstate.ExecutionReport, error) {
	return c.call(ctx, func() (workstate.ExecutionReport, error) { return c.Executor.Status(ctx, id) })
}

// Cancel counts the call and asks the bridge.
func (c *f2Counting) Cancel(ctx context.Context, id string) (workstate.ExecutionReport, error) {
	return c.call(ctx, func() (workstate.ExecutionReport, error) { return c.Executor.Cancel(ctx, id) })
}

// call runs one executor call and records it under its kind.
func (c *f2Counting) call(ctx context.Context, do func() (workstate.ExecutionReport, error)) (workstate.ExecutionReport, error) {
	_, fast := ctx.Deadline()
	ref, safety, assigned := workruntime.ReconcileCall(ctx)
	if fast {
		c.mu.Lock()
		c.fast++
		c.maxFast = max(c.maxFast, c.fast)
		if safety {
			c.safety++
			c.maxSafety = max(c.maxSafety, c.safety)
		} else if c.assigned[ref.ExecutionRequestID].IsZero() {
			c.assigned[ref.ExecutionRequestID] = assigned
		}
		c.mu.Unlock()
	}
	start := time.Now()
	rep, err := do()
	elapsed := time.Since(start)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !fast {
		c.longDur = append(c.longDur, elapsed)
		return rep, err
	}
	c.fast--
	if safety {
		c.safety--
	}
	c.fastDur = append(c.fastDur, elapsed)
	if err != nil {
		c.fastTimeouts++
	}
	return rep, err
}

// snapshot returns copies of the durations of the fast and the long calls, and the number of fast calls that timed out.
func (c *f2Counting) snapshot() (fast, long []time.Duration, timeouts int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.fastDur...), append([]time.Duration(nil), c.longDur...), c.fastTimeouts
}

// peakFast returns the most fast calls that were in flight at once.
func (c *f2Counting) peakFast() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.maxFast
}

func (c *f2Counting) safetyPeakAndAssignments() (peak int, assignments map[string]time.Time, calls map[int]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.maxSafety, maps.Clone(c.assigned), maps.Clone(c.callCounts)
}

func (c *f2Counting) recordTiming(timing workruntime.DispatchTiming) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.callCounts[timing.NetworkCalls]++
	for _, r := range timing.Results {
		if timing.Point && r.WaitingForAck {
			c.pointWaitACK[r.ExecutionRequestID] = true
		}
		if !r.AppliedAt.IsZero() && c.applied[r.ExecutionRequestID].IsZero() {
			c.applied[r.ExecutionRequestID] = r.AppliedAt
		}
	}
	if timing.Point && len(timing.Results) >= 2 {
		c.pointPairs = append(c.pointPairs, timing)
	}
}

func (c *f2Counting) pointWaitsForAck(exec string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pointWaitACK[exec]
}

func (c *f2Counting) resultTimings() (applied map[string]time.Time, pointPairs []workruntime.DispatchTiming) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.applied), slices.Clone(c.pointPairs)
}

// f2Rig is the held path of one computer over the real pieces: a worksqlite store in a fresh directory, the bridge over machinehttp to
// f2Core, the queue of production and its runs wait. Start and the delivery of the execute are local (heldStart): the held path does not
// change them.
type f2Rig struct {
	t       *testing.T
	ctx     context.Context
	dir     string
	store   *worksqlite.Store
	core    *f2Core
	bridge  *workbridge.Bridge
	counter *f2Counting
	exec    workstate.Executor
	results *workruntime.RecordResult
	disp    *workruntime.Dispatch
	clk     ports.Clock
	logger  *slog.Logger
	wake    chan workruntime.AttemptPoints
	known   map[string]bool
	acked   map[string]time.Time
}

// newF2Rig opens the store and the fake Core and starts the queue; everything is closed at the end of the test, in order.
func newF2Rig(t *testing.T) *f2Rig {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod data dir: %v", err)
	}
	store, err := worksqlite.Open(ctx, dir, clock.NewSystem())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	core := newF2Core(t)
	client := machinehttp.NewClient(core.srv.URL, 35*time.Second, routeSigner{})
	bridge, err := workbridge.New(client, "host-1", store, workbridge.WithHeldTimeout(35*time.Second))
	if err != nil {
		t.Fatalf("bridge: %v", err)
	}
	logger := slog.New(slog.DiscardHandler)
	clk := clock.NewSystem()
	counter := &f2Counting{
		Executor: bridge, assigned: make(map[string]time.Time), applied: make(map[string]time.Time),
		pointWaitACK: make(map[string]bool), callCounts: make(map[int]int),
	}
	exec := runIDRecorder{Executor: counter, store: store, logger: logger}
	results := workruntime.NewRecordResult(store).WithClock(clk)
	disp := workruntime.NewDispatch(workruntime.NewReconcile(store, store, exec, results), clk, logger).
		WithTiming(counter.recordTiming).
		WithCurrentRun(func(ctx context.Context, ref workruntime.AttemptRef) (bool, error) {
			return currentOpenRun(ctx, store, ref)
		})
	r := &f2Rig{
		t: t, ctx: ctx, dir: dir, store: store, core: core, bridge: bridge, counter: counter, exec: exec,
		results: results, disp: disp, clk: clk, logger: logger, wake: make(chan workruntime.AttemptPoints), known: map[string]bool{}, acked: map[string]time.Time{},
	}
	runDone := make(chan error, 1)
	go func() { runDone <- disp.Run(ctx, r.wake) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-runDone:
			if err != nil {
				t.Errorf("queue: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("the queue did not stop")
		}
	})
	return r
}

// watch runs the runs wait of production beside the queue until the test ends.
func (r *f2Rig) watch() {
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan error, 1)
	go func() { done <- runRunsWait(ctx, r.store, r.bridge, r.wake, r.clk, r.logger) }()
	r.t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			r.t.Errorf("runs wait: %v", err)
		}
	})
}

// load reads a work, failing the test on error.
func (r *f2Rig) load(id string) work.State {
	r.t.Helper()
	st, err := r.store.Load(r.ctx, id)
	if err != nil {
		r.t.Fatalf("load %s: %v", id, err)
	}
	return st
}

// work registers a work with room for many open attempts, confirms it, and accepts the items; nothing is started yet.
func (r *f2Rig) work(id string, items ...string) {
	r.t.Helper()
	w := work.Work{
		ID: id, OwnerID: "owner", RepresentativeID: "alice",
		Participants:   []work.Participant{{ID: "alice", AgentID: "agent-a"}},
		ConfigRevision: "rev-1",
		Limits:         work.Limits{MaxParallelPerParticipant: 1000, MaxAttempts: 1000},
	}
	if _, err := workruntime.NewRegisterWork(r.store).Execute(r.ctx, workruntime.RegisterWorkRequest{CommandID: "register-" + id, Origin: threadcore.OriginSystem, Work: w}); err != nil {
		r.t.Fatalf("register %s: %v", id, err)
	}
	r.deliver()
	for _, item := range items {
		accept := work.AcceptMessageInput{ItemID: item, MessageID: "msg-" + item, AuthorID: "human", Text: "write", AddressedTo: "alice"}
		if _, err := workruntime.NewCommand(r.store).Execute(r.ctx, workruntime.CommandRequest{WorkID: id, CommandID: "accept-" + item, Actor: "human", Origin: threadcore.OriginHuman, Op: accept}); err != nil {
			r.t.Fatalf("accept %s: %v", item, err)
		}
	}
}

// deliver sends the outbox through the local start, so the executes are acknowledged and their attempts run.
func (r *f2Rig) deliver() {
	r.t.Helper()
	start := &heldStart{started: make(chan time.Time, 1024)}
	outbox := &f2AckOutbox{Outbox: r.store, pending: make(map[int64]string), acked: r.acked}
	if _, err := workruntime.NewDeliver(r.store, outbox, acceptingRegistrar{}, start, r.results).Execute(r.ctx); err != nil {
		r.t.Fatalf("deliver: %v", err)
	}
}

type f2AckOutbox struct {
	workstate.Outbox
	pending map[int64]string
	acked   map[string]time.Time
}

// Pending remembers which execute each pending outbox ID belongs to.
func (o *f2AckOutbox) Pending(ctx context.Context, limit int) ([]workstate.Pending, error) {
	batch, err := o.Outbox.Pending(ctx, limit)
	for _, p := range batch {
		if p.Outgoing.Kind == work.OutgoingExecute {
			o.pending[p.ID] = p.Outgoing.ExecutionRequestID
		}
	}
	return batch, err
}

// AckDelivery records the point after the SQLite execute acknowledgement commits.
func (o *f2AckOutbox) AckDelivery(ctx context.Context, id int64) (acked, accepted bool, err error) {
	acked, accepted, err = o.Outbox.AckDelivery(ctx, id)
	if err != nil {
		return false, false, err
	}
	if exec := o.pending[id]; exec != "" {
		o.acked[exec] = time.Now()
	}
	return acked, accepted, nil
}

// start schedules the accepted items of the works, starts them, and gives each new attempt its run in Core and in the store.
func (r *f2Rig) start(ids ...string) {
	r.t.Helper()
	for _, id := range ids {
		if _, err := testSchedule(r.store).Execute(r.ctx, workruntime.ScheduleRequest{WorkID: id, Origin: threadcore.OriginSystem}); err != nil {
			r.t.Fatalf("schedule %s: %v", id, err)
		}
	}
	r.deliver()
	for _, id := range ids {
		for _, a := range r.load(id).Attempts {
			if a.Outcome != work.OutcomeOpen || r.known[a.ExecutionRequestID] {
				continue
			}
			run := "run-" + a.ExecutionRequestID
			r.core.register(a.ExecutionRequestID, run)
			if err := r.store.RecordRunID(r.ctx, a.ExecutionRequestID, run); err != nil {
				r.t.Fatalf("record run: %v", err)
			}
			r.known[a.ExecutionRequestID] = true
		}
	}
}

// execs maps the items of a work to the execution requests of its open attempts.
func (r *f2Rig) execs(id string) map[string]string {
	out := map[string]string{}
	for _, a := range r.load(id).Attempts {
		if a.Outcome == work.OutcomeOpen {
			out[a.ItemID] = a.ExecutionRequestID
		}
	}
	return out
}

// isOpen reports whether the attempt of one execution request is still open in the store.
func (r *f2Rig) isOpen(id, execID string) bool {
	for _, a := range r.load(id).Attempts {
		if a.ExecutionRequestID == execID {
			return a.Outcome == work.OutcomeOpen
		}
	}
	r.t.Fatalf("work %s has no attempt of %s", id, execID)
	return false
}

// tick runs one reconciliation pass over the works, as the periodic tick does, and hands the attempts to the queue.
func (r *f2Rig) tick(ids ...string) {
	r.t.Helper()
	if err := r.disp.Safety(r.ctx, ids); err != nil {
		r.t.Fatalf("safety pass: %v", err)
	}
}

// schema returns the schema and the user version of the work database, read through a second read-only connection.
func (r *f2Rig) schema(t *testing.T) string {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(r.dir, "work.db")+"?mode=ro")
	if err != nil {
		t.Fatalf("open schema: %v", err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(r.ctx, "SELECT type || ' ' || name || ' ' || IFNULL(sql, '') FROM sqlite_master ORDER BY type, name")
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var b strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scan schema: %v", err)
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("schema rows: %v", err)
	}
	var version int
	if err := db.QueryRowContext(r.ctx, "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("user version: %v", err)
	}
	fmt.Fprintf(&b, "user_version=%d", version)
	return b.String()
}

// f2WaitFor polls cond until it holds and fails the test when limit ends first. The polling only looks; the measured times come from
// the timestamps the fixture records.
func f2WaitFor(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %v", what, limit)
		}
		<-time.After(5 * time.Millisecond)
	}
}

// TestF2SequenceOverRealHTTP checks the rollout of design fix C over real HTTP and SQLite: a Core that holds the runs wait (phase 2), then a
// Core that refuses it (pre-phase 2), then one that holds it again. The wait settles the first attempt alone; while the Core refuses, only the
// reconciliation tick settles the attempt; after the Core holds the wait again, the probe settles the last attempt, and the probe comes
// 5 s after the refusal.
func TestF2SequenceOverRealHTTP(t *testing.T) {
	r := newF2Rig(t)
	r.work("seq", "a", "b", "c")
	r.watch()
	r.start("seq")
	ex := r.execs("seq")
	// The first status of every open attempt comes from the start. A status read before a commit may settle an attempt, so each of
	// them is read before the first commit.
	for _, e := range ex {
		f2WaitFor(t, 5*time.Second, "the first status of an open attempt", func() bool { return r.core.statusCallsOf(e) >= 1 })
	}
	r.core.commit(ex["a"], workbridgev1.StatusSucceeded)
	f2WaitFor(t, 5*time.Second, "the held wait settles the first attempt", func() bool { return !r.isOpen("seq", ex["a"]) })

	r.core.setRefuse(true)
	r.core.commit(ex["b"], workbridgev1.StatusSucceeded)
	<-time.After(300 * time.Millisecond)
	if !r.isOpen("seq", ex["b"]) {
		t.Fatal("a refused wait settled the attempt before the reconciliation tick")
	}
	before := r.core.statusCallsOf(ex["c"])
	r.tick("seq")
	f2WaitFor(t, 5*time.Second, "the reconciliation tick settles the attempt while the wait is refused", func() bool { return !r.isOpen("seq", ex["b"]) })
	// The tick's status of the last attempt is read before the lifted refusal and its commit, so only the probe can settle it.
	f2WaitFor(t, 5*time.Second, "the tick reads the last attempt", func() bool { return r.core.statusCallsOf(ex["c"]) > before })

	r.core.setRefuse(false)
	r.core.commit(ex["c"], workbridgev1.StatusSucceeded)
	f2WaitFor(t, 8*time.Second, "the held wait settles the last attempt after the probe", func() bool { return !r.isOpen("seq", ex["c"]) })
	if got := r.core.waits.Load(); got < 3 {
		t.Fatalf("held waits received = %d, want the first wait, the refused one and the probe", got)
	}
	if gap := r.core.firstWaitAfterRefusal(); gap < 4500*time.Millisecond {
		t.Fatalf("the first wait after the refusal came %v later, want the probe after the 5 s pause", gap)
	} else {
		t.Logf("probe after the refusal: %v", gap)
	}
}

// TestF2RollbackToThePlainReconcileKeepsTheDatabase checks the rollback of design fix C: a workcore of the previous build reads the same
// database with the plain reconciliation pass and no runs wait. The schema and the user version are the same after the rollback, and the
// old pass settles the attempt the held path left open while the Core refused the wait.
func TestF2RollbackToThePlainReconcileKeepsTheDatabase(t *testing.T) {
	r := newF2Rig(t)
	r.work("roll", "a", "b")
	r.watch()
	r.start("roll")
	ex := r.execs("roll")
	before := r.schema(t)

	r.core.commit(ex["a"], workbridgev1.StatusSucceeded)
	f2WaitFor(t, 5*time.Second, "the held wait settles the first attempt", func() bool { return !r.isOpen("roll", ex["a"]) })
	r.core.setRefuse(true)
	r.core.commit(ex["b"], workbridgev1.StatusSucceeded)

	res, err := workruntime.NewReconcile(r.store, r.store, r.exec, r.results).Execute(r.ctx, []string{"roll"})
	if err != nil {
		t.Fatalf("the previous build's reconciliation: %v", err)
	}
	if len(res.Retry) != 0 {
		t.Fatalf("the previous build's reconciliation left calls to retry: %+v", res.Retry)
	}
	if r.isOpen("roll", ex["b"]) {
		t.Fatal("the previous build did not settle the attempt the held path left open")
	}
	if after := r.schema(t); after != before {
		t.Fatalf("the schema changed across the rollback:\n%s\n---\n%s", before, after)
	}
}

// TestF2NoFinalStatusIsLostWhenASignalArrivesDuringACall checks design fix C: a signal that arrives while a status call runs is not hidden
// by the answer of that call. The call reads "running" before the Core commits the final status; the signal of the commit asks again, and
// the final status is recorded.
func TestF2NoFinalStatusIsLostWhenASignalArrivesDuringACall(t *testing.T) {
	r := newF2Rig(t)
	r.work("late", "a")
	r.watch()
	r.start("late")
	ex := r.execs("late")["a"]
	f2WaitFor(t, 5*time.Second, "the first status call of the attempt", func() bool { return r.core.statusCallsOf(ex) >= 1 })
	base := r.core.statusCallsOf(ex)

	r.core.setReadAtStart(true)
	r.core.setStatusDelay(300 * time.Millisecond)
	r.core.commit(ex, workbridgev1.StatusRunning)
	f2WaitFor(t, 5*time.Second, "the call of the signal starts", func() bool { return r.core.statusCallsOf(ex) > base })
	r.core.commit(ex, workbridgev1.StatusSucceeded)
	f2WaitFor(t, 5*time.Second, "the final status is recorded", func() bool { return !r.isOpen("late", ex) })
	if got := r.core.statusCallsOf(ex) - base; got < 2 {
		t.Fatalf("status calls after the signal = %d, want the stale answer and the asking after it", got)
	}
}
