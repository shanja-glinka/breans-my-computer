package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workbridge"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func addWatchedAttempt(t *testing.T, store *worksqlite.Store, id string) string {
	t.Helper()
	ctx := t.Context()
	w := heldWork()
	w.ID = id
	if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{
		CommandID: "register", Origin: threadcore.OriginSystem, Work: w,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := workruntime.NewCommand(store).Execute(ctx, workruntime.CommandRequest{
		WorkID: id, CommandID: "accept", Actor: "human", Origin: threadcore.OriginHuman,
		Op: work.AcceptMessageInput{ItemID: "item", MessageID: "message", AuthorID: "human", Text: "write", AddressedTo: "alice"},
	}); err != nil {
		t.Fatal(err)
	}
	scheduled, err := testSchedule(store).Execute(ctx, workruntime.ScheduleRequest{WorkID: id, Origin: threadcore.OriginSystem})
	if err != nil || len(scheduled.State.Attempts) != 1 {
		t.Fatalf("schedule: %d attempts, %v", len(scheduled.State.Attempts), err)
	}
	return scheduled.State.Attempts[0].ExecutionRequestID
}

type heldSupervisor struct {
	store             *worksqlite.Store
	socket            *workapi.Client
	arrived           <-chan struct{}
	waits             *atomic.Int32
	statusesAfterWait *atomic.Int32
}

func openHeldSupervisor(t *testing.T, unsupported bool) heldSupervisor {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	dir, err := os.MkdirTemp("/tmp", "workcore-f2-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	store, err := worksqlite.Open(ctx, dir, clock.NewSystem())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	reqID := addWatchedAttempt(t, store, "work-1")
	if _, err := workruntime.NewDeliver(store, store, acceptingRegistrar{}, heldRunExecutor{}, workruntime.NewRecordResult(store)).Execute(ctx); err != nil {
		t.Fatal(err)
	}
	const runID = "known-run"
	if err := store.RecordRunID(ctx, reqID, runID); err != nil {
		t.Fatal(err)
	}
	arrived := make(chan struct{})
	waits, statusesAfterWait := &atomic.Int32{}, &atomic.Int32{}
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/work:runs:wait"):
			var req workbridgev1.HostRunsWaitRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Runs) != 1 || req.Runs[0].RunID != runID {
				t.Errorf("held request: %+v, %v", req, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			call := waits.Add(1)
			if call == 1 {
				close(arrived)
			}
			if unsupported {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if call == 1 {
				machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RunsWaitResponse{Header: wire.V1(), Runs: []workbridgev1.RunToken{{RunID: runID, Token: "completed"}}})
				return
			}
			<-r.Context().Done()
		case strings.HasSuffix(r.URL.Path, "/work:status"):
			status := workbridgev1.StatusRunning
			if waits.Load() > 0 {
				statusesAfterWait.Add(1)
				if !unsupported {
					status = workbridgev1.StatusSucceeded
				}
			}
			machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.Report{Header: wire.V1(), ExecutionRequestID: reqID, Status: status, RunID: runID, Result: "done"})
		case strings.HasSuffix(r.URL.Path, "/work:commands"):
			machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.CommandsResponse{Header: wire.V1()})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(peer.Close)
	cfg := config.WorkCoreConfig{
		DataDir: dir, HostID: "host-1", OrchURL: peer.URL, BridgeTimeout: 35 * time.Second,
		ScheduleInterval: time.Hour, DeliverInterval: time.Hour, ReconcileInterval: time.Hour,
		PushInterval: time.Hour, CommandPoll: time.Hour, FolderPollActive: time.Hour, RequestTimeout: time.Second,
	}
	if unsupported {
		cfg.ReconcileInterval = 100 * time.Millisecond
	}
	link, err := coreExecutor(routeSigner{}, cfg, store)
	if err != nil {
		t.Fatal(err)
	}
	notes := workruntime.NewNotes()
	server, err := workapi.Listen(ctx, cfg.SocketPath(), socketDeps(store, nil, nil, cfg, notes), cfg.RequestTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	done := make(chan error, 1)
	go func() {
		done <- serveAll(ctx, server, store, link.exec, link.reg, link.proj, cfg, notes, nil, nil, nil, slog.New(slog.DiscardHandler))
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve workcore: %v", err)
		}
	})
	return heldSupervisor{
		store: store, socket: workapi.NewClient(cfg.SocketPath(), time.Second),
		arrived: arrived, waits: waits, statusesAfterWait: statusesAfterWait,
	}
}

func waitHeldCondition(t *testing.T, condition func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for !condition() {
		if !sleepCtx(ctx, 10*time.Millisecond) {
			t.Fatal("condition did not become true before the timeout")
		}
	}
}

func TestProductionBridgeCompletionWakesReconciliation(t *testing.T) {
	supervisor := openHeldSupervisor(t, false)
	waitHeldCondition(t, func() bool {
		state, err := supervisor.store.Load(t.Context(), "work-1")
		return err == nil && supervisor.statusesAfterWait.Load() != 0 && len(state.Attempts) == 1 && state.Attempts[0].Outcome != work.OutcomeOpen
	})
}

func TestProductionRunWait404KeepsSocketAndFallbackTick(t *testing.T) {
	supervisor := openHeldSupervisor(t, true)
	select {
	case <-supervisor.arrived:
	case <-time.After(3 * time.Second):
		t.Fatal("run wait did not reach the server")
	}
	waitHeldCondition(t, func() bool { return supervisor.statusesAfterWait.Load() >= 2 })
	if err := supervisor.socket.Ping(t.Context()); err != nil {
		t.Fatalf("socket after the unsupported route: %v", err)
	}
	if got := supervisor.waits.Load(); got != 1 {
		t.Fatalf("unsupported route received %d calls, want one", got)
	}
}

func TestStartupReconciliationYieldsToPointAfterFastCancelDeadline(t *testing.T) {
	r := newF2Rig(t)
	const workID = "startup"
	r.work(workID, "slow", "ready", "idle")
	r.start(workID)
	execs := r.execs(workID)
	r.stop(workID, "slow")
	r.deliver() // The delivered cancel left the item stopping.
	r.core.setCancelDelay(execs["slow"], 2*time.Second)

	coverage := &heldRunCoverage{}
	refs := make(map[workruntime.AttemptRef]struct{})
	for _, id := range execs {
		refs[workruntime.AttemptRef{WorkID: workID, ExecutionRequestID: id}] = struct{}{}
	}
	coverage.refs.Store(&refs)
	points := make(chan workruntime.AttemptPoints)
	cfg := config.WorkCoreConfig{ScheduleInterval: time.Hour, DeliverInterval: time.Hour, ReconcileInterval: time.Hour}
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan error, 1)
	go func() {
		done <- runSchedulerWithNotes(ctx, r.store, withCoreRoutes(r.store, r.exec), acceptingRegistrar{}, cfg, workruntime.NewNotes(), nil,
			schedWakes{attempts: points, coverage: coverage}, r.logger)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("scheduler: %v", err)
		}
	})
	f2WaitFor(t, time.Second, "startup sends the stopping attempt's fast cancel", func() bool { return r.counter.peakFast() != 0 })
	r.core.commit(execs["ready"], workbridgev1.StatusSucceeded)
	select {
	case points <- workruntime.AttemptPoints{Refs: []workruntime.AttemptRef{{WorkID: workID, ExecutionRequestID: execs["ready"]}}}:
	case <-time.After(time.Second):
		t.Fatal("startup reconciliation blocked the point signal")
	}
	f2WaitFor(t, time.Second, "the point settles after the fast cancel times out", func() bool { return !r.isOpen(workID, execs["ready"]) })
	fast, _, timeouts := r.counter.snapshot()
	if timeouts == 0 || len(fast) == 0 || fast[0] > 250*time.Millisecond {
		t.Fatalf("startup fast cancel did not time out near its 120 ms deadline: calls %v, failures %d", fast, timeouts)
	}
	if got := r.core.statusCallsOf(execs["idle"]); got != 0 {
		t.Fatalf("startup read a covered attempt with no point signal %d times", got)
	}
}

type waitConfigSigner struct {
	called int
	body   workbridgev1.HostCommandsRequest
}

// Sign reads the command request and aborts before opening a listener or sending anything.
func (s *waitConfigSigner) Sign(r *http.Request, _ string) error {
	s.called++
	if err := json.NewDecoder(r.Body).Decode(&s.body); err != nil {
		return err
	}
	return errors.New("stop at signing")
}

func TestCoreExecutorShortTimeoutUsesThePlainCommandBridge(t *testing.T) {
	cfg := config.WorkCoreConfig{HostID: "host-1", OrchURL: "http://127.0.0.1:18616", BridgeTimeout: 10 * time.Second}
	signer := &waitConfigSigner{}
	link, err := coreExecutor(signer, cfg, openHeldStore(t))
	if err != nil {
		t.Fatal(err)
	}
	waiter, ok := link.proj.(runsWaiter)
	if !ok {
		t.Fatal("the production projector cannot serve the optional run wait")
	}
	if _, err := waiter.WaitRuns(t.Context(), []workbridgev1.RunToken{{RunID: "run"}}, workbridgev1.MaxWaitMS); !errors.Is(err, workbridge.ErrWaitUnsupported) {
		t.Fatalf("short timeout enabled the run wait: %v", err)
	}
	if _, err := link.proj.PollCommands(t.Context(), 2); err == nil || !strings.Contains(err.Error(), "stop at signing") {
		t.Fatalf("command poll did not reach signing: %v", err)
	}
	if signer.called != 1 || signer.body.Limit != 2 || signer.body.WaitMS != 0 {
		t.Fatalf("short timeout signed %d calls, last body %+v", signer.called, signer.body)
	}
}

type runWaitFunc func(context.Context, []workbridgev1.RunToken, int) ([]workbridgev1.RunToken, error)

// WaitRuns calls the fixture's handler.
func (f runWaitFunc) WaitRuns(ctx context.Context, runs []workbridgev1.RunToken, waitMS int) ([]workbridgev1.RunToken, error) {
	return f(ctx, runs, waitMS)
}

func TestRunCoverageExcludesUnknownRunsAndClearsOnRefusal(t *testing.T) {
	runs := pagedRunsOf(2)
	open := &signalOpenRuns{runs: runs}
	coverage := &heldRunCoverage{}
	known := workruntime.AttemptRef{WorkID: runs[0].WorkID, ExecutionRequestID: runs[0].ExecutionRequestID}
	unknown := workruntime.AttemptRef{WorkID: runs[1].WorkID, ExecutionRequestID: runs[1].ExecutionRequestID}
	refuse := make(chan struct{})
	waits := runWaitFunc(func(ctx context.Context, page []workbridgev1.RunToken, _ int) ([]workbridgev1.RunToken, error) {
		if page[0].Token == "" {
			return []workbridgev1.RunToken{{RunID: runs[0].RunID, Token: "v1"}, {RunID: runs[1].RunID}}, nil
		}
		select {
		case <-refuse:
			return nil, workbridge.ErrWaitUnsupported
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	wake := make(chan workruntime.AttemptPoints, 1)
	go func() {
		done <- runRunsWait(ctx, open, waits, wake, clock.NewSystem(), slog.New(slog.DiscardHandler), coverage)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("runs wait: %v", err)
		}
	})
	if got := recvWake(t, wake); len(got) != 1 || got[0].ExecutionRequestID != known.ExecutionRequestID || !got[0].Baseline {
		t.Fatalf("initial wake = %+v, want the known run as a baseline observation", got)
	}
	waitHeldCondition(t, func() bool { return coverage.covers(known) })
	if coverage.covers(unknown) {
		t.Fatal("the wait cannot cover a run unknown to Orchestrator")
	}
	close(refuse)
	waitHeldCondition(t, func() bool { return !coverage.covers(known) })
}

type unsupportedRunProjector struct {
	heldProjector
	runWaitFunc
}

type fallbackTickExecutor struct {
	heldRunExecutor
	statuses chan struct{}
}

// Status records each status check and leaves the attempt open for the next tick.
func (e fallbackTickExecutor) Status(ctx context.Context, id string) (workstate.ExecutionReport, error) {
	select {
	case e.statuses <- struct{}{}:
	default:
	}
	return e.heldRunExecutor.Status(ctx, id)
}

func TestManagedWorkLoopsKeepReconcilingAfterWaitIsDisabled(t *testing.T) {
	store := openHeldStore(t)
	req := addWatchedAttempt(t, store, "work-1")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	exec := fallbackTickExecutor{statuses: make(chan struct{}, 10)}
	reg := acceptingRegistrar{}
	if _, err := workruntime.NewDeliver(store, store, reg, exec, workruntime.NewRecordResult(store)).Execute(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordRunID(ctx, req, "run-9"); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{}, 1)
	proj := &unsupportedRunProjector{runWaitFunc: func(context.Context, []workbridgev1.RunToken, int) ([]workbridgev1.RunToken, error) {
		select {
		case waited <- struct{}{}:
		default:
		}
		return nil, workbridge.ErrWaitUnsupported
	}}
	cfg := config.WorkCoreConfig{
		ScheduleInterval: time.Hour, DeliverInterval: time.Hour, ReconcileInterval: 100 * time.Millisecond,
		PushInterval: time.Hour, CommandPoll: time.Hour, BridgeTimeout: 35 * time.Second,
	}
	errs := make(chan error, 16)
	var wg sync.WaitGroup
	runManagedWorkLoops(ctx, &wg, errs, store, exec, reg, proj, cfg, workruntime.NewNotes(), nil, nil, nil, slog.New(slog.DiscardHandler))
	defer func() { cancel(); wg.Wait() }()
	select {
	case <-waited:
	case <-ctx.Done():
		t.Fatal("the waiter did not start")
	}
	for range 2 {
		select {
		case <-exec.statuses:
		case err := <-errs:
			t.Fatalf("the optional wait reported a supervisor exit: %v", err)
		case <-ctx.Done():
			t.Fatal("fallback reconciliation stopped")
		}
	}
	select {
	case <-waited:
		t.Fatal("the unsupported wait was called again")
	case err := <-errs:
		t.Fatalf("the optional wait reported a supervisor exit: %v", err)
	default:
	}
}

func TestManagedWorkLoopsShortTimeoutLogsOnceAndLeavesWaitOff(t *testing.T) {
	store := openHeldStore(t)
	req := addWatchedAttempt(t, store, "work-1")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	exec := fallbackTickExecutor{statuses: make(chan struct{}, 10)}
	reg := acceptingRegistrar{}
	if _, err := workruntime.NewDeliver(store, store, reg, exec, workruntime.NewRecordResult(store)).Execute(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordRunID(ctx, req, "run-9"); err != nil {
		t.Fatal(err)
	}
	var waiterCalls atomic.Int32
	proj := &unsupportedRunProjector{runWaitFunc: func(context.Context, []workbridgev1.RunToken, int) ([]workbridgev1.RunToken, error) {
		waiterCalls.Add(1)
		return nil, workbridge.ErrWaitUnsupported
	}}
	cfg := config.WorkCoreConfig{
		ScheduleInterval: time.Hour, DeliverInterval: time.Hour, ReconcileInterval: 100 * time.Millisecond,
		PushInterval: time.Hour, CommandPoll: time.Hour, BridgeTimeout: 10 * time.Second,
	}
	var logs bytes.Buffer
	errs := make(chan error, 16)
	var wg sync.WaitGroup
	runManagedWorkLoops(ctx, &wg, errs, store, exec, reg, proj, cfg, workruntime.NewNotes(), nil, nil, nil, slog.New(slog.NewJSONHandler(&logs, nil)))
	defer func() { cancel(); wg.Wait() }()
	for range 2 {
		select {
		case <-exec.statuses:
		case err := <-errs:
			t.Fatalf("short timeout stopped the supervisor: %v", err)
		case <-ctx.Done():
			t.Fatal("the fallback tick did not run")
		}
	}
	cancel()
	wg.Wait()
	if waiterCalls.Load() != 0 || strings.Count(logs.String(), "Work bridge timeout is too short for held requests") != 1 {
		t.Fatalf("waiter calls=%d, logs=%s", waiterCalls.Load(), logs.String())
	}
}

func TestRunWaitRefreshesWhenNewRunIsRecorded(t *testing.T) {
	store := openHeldStore(t)
	first := addWatchedAttempt(t, store, "work-1")
	second := addWatchedAttempt(t, store, "work-2")
	if err := store.RecordRunID(t.Context(), first, "first"); err != nil {
		t.Fatal(err)
	}
	asked := make(chan []workbridgev1.RunToken, 2)
	var calls int
	waiter := runWaitFunc(func(ctx context.Context, runs []workbridgev1.RunToken, _ int) ([]workbridgev1.RunToken, error) {
		calls++
		asked <- runs
		if calls == 1 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, workbridge.ErrWaitUnsupported
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runRunsWait(ctx, store, waiter, nil, clock.NewSystem(), slog.New(slog.DiscardHandler))
	}()
	select {
	case runs := <-asked:
		if len(runs) != 1 || runs[0].RunID != "first" {
			t.Fatalf("initial watch = %v", runs)
		}
	case <-ctx.Done():
		t.Fatal("initial watch did not start")
	}
	if err := store.RecordRunID(ctx, second, "second"); err != nil {
		t.Fatal(err)
	}
	select {
	case runs := <-asked:
		if len(runs) != 2 || runs[0].RunID != "second" && runs[1].RunID != "second" {
			t.Fatalf("updated watch = %v", runs)
		}
	case <-ctx.Done():
		t.Fatal("the recorded run did not refresh the active wait")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// signalOpenRuns is an open-run source whose changes the test sends, as the store does when a run is recorded or a set closes.
type signalOpenRuns struct {
	mu      sync.Mutex
	runs    []worksqlite.OpenRun
	changes chan struct{}
}

// OpenRuns returns the open runs after the cursor, in execution request order.
func (o *signalOpenRuns) OpenRuns(_ context.Context, after string, limit int) ([]worksqlite.OpenRun, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []worksqlite.OpenRun
	for _, run := range o.runs {
		if run.ExecutionRequestID > after {
			out = append(out, run)
		}
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// RunChanges returns the channel that the next set closes.
func (o *signalOpenRuns) RunChanges() <-chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.changes == nil {
		o.changes = make(chan struct{})
	}
	return o.changes
}

// set replaces the open runs and wakes the readers that wait for a change.
func (o *signalOpenRuns) set(runs []worksqlite.OpenRun) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.runs = runs
	if o.changes != nil {
		close(o.changes)
		o.changes = nil
	}
}

// pagedRunsOf returns n open runs named run-000 onward, one execution request each.
func pagedRunsOf(n int) []worksqlite.OpenRun {
	runs := make([]worksqlite.OpenRun, 0, n)
	for i := range n {
		id := fmt.Sprintf("run-%03d", i)
		runs = append(runs, worksqlite.OpenRun{WorkID: "work", ExecutionRequestID: id, RunID: id})
	}
	return runs
}

// waitCall is one held runs wait that the fixture received.
type waitCall struct {
	runs   []workbridgev1.RunToken
	waitMS int
}

// recordingWaits records every call and answers it with handle.
type recordingWaits struct {
	mu     sync.Mutex
	calls  []waitCall
	handle func(context.Context, []workbridgev1.RunToken, int) ([]workbridgev1.RunToken, error)
}

// WaitRuns records the call and answers it through handle, without holding the lock.
func (r *recordingWaits) WaitRuns(ctx context.Context, runs []workbridgev1.RunToken, waitMS int) ([]workbridgev1.RunToken, error) {
	r.mu.Lock()
	r.calls = append(r.calls, waitCall{runs: append([]workbridgev1.RunToken(nil), runs...), waitMS: waitMS})
	r.mu.Unlock()
	return r.handle(ctx, runs, waitMS)
}

// callsOf returns the calls recorded so far.
func (r *recordingWaits) callsOf() []waitCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]waitCall(nil), r.calls...)
}

// TestRunWaitHoldsEachPageAsItsOwnRequest checks design fix C: more than one page of open runs is held as one request per page, so the
// answer of the last page wakes the reconciliation while the first page is still held, and the held pages carry the full hold.
func TestRunWaitHoldsEachPageAsItsOwnRequest(t *testing.T) {
	open := &signalOpenRuns{runs: pagedRunsOf(workbridgev1.MaxRunsPerWait + 1)}
	last := open.runs[workbridgev1.MaxRunsPerWait]
	waits := &recordingWaits{handle: func(ctx context.Context, runs []workbridgev1.RunToken, _ int) ([]workbridgev1.RunToken, error) {
		if len(runs) == 1 && runs[0].Token == "" {
			return []workbridgev1.RunToken{{RunID: last.RunID, Token: "t1"}}, nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	wake := make(chan workruntime.AttemptPoints, 4)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runRunsWait(ctx, open, waits, wake, clock.NewSystem(), slog.New(slog.DiscardHandler)) }()
	if got := recvWake(t, wake); len(got) != 1 || got[0].ExecutionRequestID != last.ExecutionRequestID {
		t.Fatalf("wake = %+v, want the run of the last page", got)
	}
	waitHeldCondition(t, func() bool { return len(waits.callsOf()) >= 3 })
	var full, single bool
	for _, c := range waits.callsOf() {
		full = full || (len(c.runs) == workbridgev1.MaxRunsPerWait && c.waitMS == workbridgev1.MaxWaitMS)
		single = single || (len(c.runs) == 1 && c.waitMS == workbridgev1.MaxWaitMS)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !full || !single {
		t.Fatalf("calls %+v: want the full page and the last page each held for the full hold", waits.callsOf())
	}
}

// TestRunWaitDropsTheTokenOfAClosedRun checks design fix C: a page whose runs did not change keeps its request, and a run that closed
// loses its token, so a run read again after a repair starts with an empty token.
func TestRunWaitDropsTheTokenOfAClosedRun(t *testing.T) {
	open := &signalOpenRuns{runs: pagedRunsOf(workbridgev1.MaxRunsPerWait + 1)}
	last := open.runs[workbridgev1.MaxRunsPerWait]
	var answered atomic.Bool
	closed := make(chan struct{}, 1)
	waits := &recordingWaits{handle: func(ctx context.Context, runs []workbridgev1.RunToken, _ int) ([]workbridgev1.RunToken, error) {
		if len(runs) == 1 && runs[0].Token == "" && answered.CompareAndSwap(false, true) {
			return []workbridgev1.RunToken{{RunID: last.RunID, Token: "t1"}}, nil
		}
		if len(runs) == 1 && runs[0].Token == "t1" {
			<-ctx.Done()
			closed <- struct{}{}
			return nil, ctx.Err()
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	wake := make(chan workruntime.AttemptPoints, 4)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runRunsWait(ctx, open, waits, wake, clock.NewSystem(), slog.New(slog.DiscardHandler)) }()
	recvWake(t, wake)
	// The page of the last run is held again with its token before the run closes; a run that closed before its page was asked again
	// is simply not asked, which is not what this test is about.
	waitHeldCondition(t, func() bool {
		for _, c := range waits.callsOf() {
			if len(c.runs) == 1 && c.runs[0].Token == "t1" {
				return true
			}
		}
		return false
	})
	open.set(pagedRunsOf(workbridgev1.MaxRunsPerWait))
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the page of the closed run was not stopped")
	}
	open.set(pagedRunsOf(workbridgev1.MaxRunsPerWait + 1))
	waitHeldCondition(t, func() bool {
		for _, c := range waits.callsOf() {
			if len(c.runs) == 1 && c.runs[0] == (workbridgev1.RunToken{RunID: last.RunID}) {
				return true
			}
		}
		return false
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestRunWaitRotatesBeyondTheFanOut checks design fix C: a set of more than eight pages rotates one page at a time with the short hold,
// as before, and no request carries the full hold.
func TestRunWaitRotatesBeyondTheFanOut(t *testing.T) {
	open := &signalOpenRuns{runs: pagedRunsOf(heldFanOut*workbridgev1.MaxRunsPerWait + 1)}
	waits := &recordingWaits{handle: func(context.Context, []workbridgev1.RunToken, int) ([]workbridgev1.RunToken, error) {
		return nil, nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runRunsWait(ctx, open, waits, make(chan workruntime.AttemptPoints, 1), clock.NewSystem(), slog.New(slog.DiscardHandler))
	}()
	waitHeldCondition(t, func() bool { return len(waits.callsOf()) >= 1 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, c := range waits.callsOf() {
		if c.waitMS != int(heldRotateHold.Milliseconds()) || len(c.runs) != workbridgev1.MaxRunsPerWait {
			t.Fatalf("rotation call = %d runs held %d ms, want a full page held %d ms", len(c.runs), c.waitMS, heldRotateHold.Milliseconds())
		}
	}
}

// TestPageCountSplitsTheSetByMaxRunsPerWait checks design fix C: the boundaries 64/65 and 256/257 of the pages, and 512/513 of the
// fan-out, which decide whether the runs wait holds pages or rotates.
func TestPageCountSplitsTheSetByMaxRunsPerWait(t *testing.T) {
	for n, want := range map[int]int{0: 0, 1: 1, 64: 1, 65: 2, 256: 4, 257: 5, 512: 8, 513: 9} {
		if got := pageCount(n); got != want {
			t.Fatalf("pageCount(%d) = %d, want %d", n, got, want)
		}
	}
	if pageCount(512) > heldFanOut || pageCount(513) <= heldFanOut {
		t.Fatalf("the fan-out holds %d pages; 512 runs must fit and 513 must rotate", heldFanOut)
	}
}

type wrongRunExecutor struct {
	report workstate.ExecutionReport
}

// Start returns a report for the other attempt.
func (e wrongRunExecutor) Start(context.Context, work.Outgoing) (workstate.ExecutionReport, error) {
	return e.report, nil
}

// Status returns a report for the other attempt.
func (e wrongRunExecutor) Status(context.Context, string) (workstate.ExecutionReport, error) {
	return e.report, nil
}

// Cancel returns a report for the other attempt.
func (e wrongRunExecutor) Cancel(context.Context, string) (workstate.ExecutionReport, error) {
	return e.report, nil
}

func TestRunRecorderDoesNotPersistAReportForAnotherAttempt(t *testing.T) {
	ctx := t.Context()
	store := openHeldStore(t)
	first := addWatchedAttempt(t, store, "work-1")
	second := addWatchedAttempt(t, store, "work-2")
	if err := store.RecordRunID(ctx, first, "first"); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordRunID(ctx, second, "second"); err != nil {
		t.Fatal(err)
	}
	wrong := wrongRunExecutor{report: workstate.ExecutionReport{ExecutionRequestID: second, RunID: "wrong", Status: workstate.ExecutionRunning}}
	rec := runIDRecorder{Executor: wrong, store: store, logger: slog.New(slog.DiscardHandler)}
	for _, call := range []func() (workstate.ExecutionReport, error){
		func() (workstate.ExecutionReport, error) {
			return rec.Start(ctx, work.Outgoing{ExecutionRequestID: first})
		},
		func() (workstate.ExecutionReport, error) { return rec.Status(ctx, first) },
		func() (workstate.ExecutionReport, error) { return rec.Cancel(ctx, first) },
	} {
		report, err := call()
		if err != nil || report.ExecutionRequestID != second || report.RunID != "wrong" {
			t.Fatalf("recorder changed the report used by the runtime: %+v, %v", report, err)
		}
	}
	runs, err := store.OpenRuns(ctx, "", 3)
	want := map[string]string{first: "first", second: "second"}
	if err != nil || len(runs) != len(want) {
		t.Fatalf("open runs = %+v, %v", runs, err)
	}
	for _, run := range runs {
		if run.RunID != want[run.ExecutionRequestID] {
			t.Fatalf("wrong report changed the attempt: %+v", run)
		}
	}
}

type resyncProjector struct {
	workstate.Projector
	calls chan time.Time
}

// PushEvents requests an event absent from the local journal on every call.
func (p resyncProjector) PushEvents(ctx context.Context, _ string, batch []workstate.JournalEvent) (workstate.PushAnswer, error) {
	select {
	case p.calls <- time.Now():
	case <-ctx.Done():
		return workstate.PushAnswer{}, ctx.Err()
	}
	return workstate.PushAnswer{ResyncFrom: batch[len(batch)-1].Seq + 1}, nil
}

func TestPushBaselineDoesNotWakeItsOwnRetry(t *testing.T) {
	store := openHeldStore(t)
	registerHeldWork(t, store, heldRunExecutor{})
	changes := store.Changes()
	pushChanges := store.PushChanges()
	acceptItem(t, store)
	<-changes // Consume the owner's journal wake before starting the push.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cfg := config.WorkCoreConfig{PushInterval: time.Second}
	peer := resyncProjector{calls: make(chan time.Time, 16)}
	done := make(chan error, 1)
	go func() {
		done <- runPush(ctx, store, peer, acceptingRegistrar{}, cfg, pushChanges, slog.New(slog.DiscardHandler))
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("push loop: %v", err)
		}
	})
	nextCall := func() time.Time {
		t.Helper()
		select {
		case at := <-peer.calls:
			return at
		case <-ctx.Done():
			t.Fatal("push did not reach Core")
			return time.Time{}
		}
	}
	started := nextCall()
	for range 7 {
		nextCall()
	}
	select {
	case <-changes:
	case <-ctx.Done():
		t.Fatal("baseline did not wake other journal consumers")
	}
	if retry := nextCall(); retry.Sub(started) < cfg.PushInterval/2 {
		t.Fatalf("baseline woke another push at %s, before the retry interval", retry.Sub(started))
	}
}
