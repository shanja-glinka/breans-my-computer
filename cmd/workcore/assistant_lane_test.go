package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worklocalbroker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// fakeLaneStore lists the executions of a test lane. A delivered Start moves from pending to active in the dispatcher.
type fakeLaneStore struct {
	pending, active []string
	err             error
}

func (s *fakeLaneStore) PendingAssistantStarts(_ context.Context, _ int) ([]string, error) {
	return append([]string(nil), s.pending...), s.err
}

func (s *fakeLaneStore) ActiveAssistantStarts(_ context.Context, _ int) ([]string, error) {
	return append([]string(nil), s.active...), s.err
}

// fakeLaneDispatch records the calls of the lane. errs holds the failures of each execution, consumed in order.
type fakeLaneDispatch struct {
	store    *fakeLaneStore
	errs     map[string][]error
	delivers []string
	waits    []string
	waitMS   int64
}

func (d *fakeLaneDispatch) next(id string) error {
	if queue := d.errs[id]; len(queue) > 0 {
		d.errs[id] = queue[1:]
		return queue[0]
	}
	return nil
}

func (d *fakeLaneDispatch) Deliver(_ context.Context, id string) error {
	d.delivers = append(d.delivers, id)
	if err := d.next(id); err != nil {
		return err
	}
	d.store.pending = dropExecution(d.store.pending, id)
	d.store.active = append(d.store.active, id)
	return nil
}

func (d *fakeLaneDispatch) Wait(_ context.Context, id string, waitMS int64) error {
	d.waits = append(d.waits, id)
	d.waitMS = waitMS
	return d.next(id)
}

// dropExecution returns ids without id.
func dropExecution(ids []string, id string) []string {
	var out []string
	for _, v := range ids {
		if v != id {
			out = append(out, v)
		}
	}
	return out
}

// newTestLane returns a lane over the fakes.
func newTestLane(store *fakeLaneStore, disp *fakeLaneDispatch) *assistantLane {
	return &assistantLane{store: store, dispatch: disp, skipped: map[string]bool{}}
}

// TestAssistantLaneDeliversEachStartOnceAndWaitsForItsAttempt checks the dispatch order: a pending Start is delivered once,
// and the next pass waits on the attempt it started with the bounded wait.
func TestAssistantLaneDeliversEachStartOnceAndWaitsForItsAttempt(t *testing.T) {
	store := &fakeLaneStore{pending: []string{"e1"}}
	disp := &fakeLaneDispatch{store: store}
	lane := newTestLane(store, disp)
	logger := slog.New(slog.DiscardHandler)
	first, err := lane.pass(t.Context(), logger)
	if err != nil || !first.progressed || first.failed {
		t.Fatalf("first pass: %+v, %v", first, err)
	}
	second, err := lane.pass(t.Context(), logger)
	if err != nil || !second.progressed || second.failed {
		t.Fatalf("second pass: %+v, %v", second, err)
	}
	// The pass that delivers a Start waits on it at once, and the next pass waits on it again; the Start itself goes out once.
	if !reflect.DeepEqual(disp.delivers, []string{"e1"}) || !reflect.DeepEqual(disp.waits, []string{"e1", "e1"}) || disp.waitMS != 20_000 {
		t.Fatalf("delivers %v, waits %v (%d ms); want one delivery and a wait of 20000 ms in each pass", disp.delivers, disp.waits, disp.waitMS)
	}
}

// TestAssistantLaneAsksAgainWithTheSameKeyAfterUnavailable checks that an unavailable host is asked again with the same
// execution id, so the Host answers the offer it already holds.
func TestAssistantLaneAsksAgainWithTheSameKeyAfterUnavailable(t *testing.T) {
	store := &fakeLaneStore{pending: []string{"e1"}}
	disp := &fakeLaneDispatch{store: store, errs: map[string][]error{"e1": {fmt.Errorf("x: %w", worklocalbroker.ErrUnavailable)}}}
	lane := newTestLane(store, disp)
	logger := slog.New(slog.DiscardHandler)
	first, err := lane.pass(t.Context(), logger)
	if err != nil || first.progressed || !first.failed {
		t.Fatalf("unavailable pass: %+v, %v", first, err)
	}
	if _, err := lane.pass(t.Context(), logger); err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if !reflect.DeepEqual(disp.delivers, []string{"e1", "e1"}) || len(store.active) != 1 {
		t.Fatalf("delivers %v, active %v; want the same key asked twice and then active", disp.delivers, store.active)
	}
}

// TestAssistantLaneSkipsAConflictAndGoesOnWithTheOthers checks that a refused execution is not asked again, and that the
// other executions of the pass still run.
func TestAssistantLaneSkipsAConflictAndGoesOnWithTheOthers(t *testing.T) {
	store := &fakeLaneStore{pending: []string{"e1", "e2"}}
	disp := &fakeLaneDispatch{store: store, errs: map[string][]error{"e1": {worklocalbroker.ErrConflict}}}
	lane := newTestLane(store, disp)
	logger := slog.New(slog.DiscardHandler)
	if _, err := lane.pass(t.Context(), logger); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	if _, err := lane.pass(t.Context(), logger); err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if !reflect.DeepEqual(disp.delivers, []string{"e1", "e2"}) || !reflect.DeepEqual(disp.waits, []string{"e2", "e2"}) {
		t.Fatalf("delivers %v, waits %v; want e1 refused once, and e2 delivered and waited in each pass", disp.delivers, disp.waits)
	}
}

// TestAssistantLaneStopsWithItsContextAndOnAStoreFailure checks that the loop ends when its context ends, and that a failure
// of the local store is returned to the caller.
func TestAssistantLaneStopsWithItsContextAndOnAStoreFailure(t *testing.T) {
	store := &fakeLaneStore{pending: []string{"e1"}}
	disp := &fakeLaneDispatch{store: store}
	lane := newTestLane(store, disp)
	logger := slog.New(slog.DiscardHandler)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := runAssistantLane(ctx, lane, logger); err != nil || len(disp.delivers) != 0 {
		t.Fatalf("cancelled loop: %v, delivers %v", err, disp.delivers)
	}
	store.err = errors.New("database is closed")
	if err := runAssistantLane(t.Context(), lane, logger); err == nil {
		t.Fatal("a store failure must stop the lane with its error")
	}
}

// fakeLaneClient answers the lane client with one state or one error.
type fakeLaneClient struct {
	state worklocalbroker.State
	err   error
}

func (c *fakeLaneClient) Start(_ context.Context, _ workleasev1.StartRequest) (worklocalbroker.State, error) {
	return c.state, c.err
}

func (c *fakeLaneClient) Status(_ context.Context, _ workleasev1.StatusRequest) (worklocalbroker.State, error) {
	return c.state, c.err
}

func (c *fakeLaneClient) WaitChanges(_ context.Context, _ workleasev1.WaitChangesRequest) (worklocalbroker.State, error) {
	return c.state, c.err
}

// TestAssistantBrokerConvertsTheLaneStateWithoutLoss checks that the broker port carries the lane state and the attested
// provider turn exactly, and that a lane failure keeps its cause.
func TestAssistantBrokerConvertsTheLaneStateWithoutLoss(t *testing.T) {
	state := worklocalbroker.State{State: workleasev1.LocalState{Version: 3, Stage: workleasev1.Running}, NativeTurnID: "native-1"}
	want := workruntime.AssistantBrokerState{State: state.State, NativeTurnID: "native-1"}
	broker := assistantBroker{client: &fakeLaneClient{state: state}}
	if got, err := broker.Start(t.Context(), workleasev1.StartRequest{}); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("start: %+v, %v; want %+v", got, err, want)
	}
	if got, err := broker.Status(t.Context(), workleasev1.StatusRequest{}); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("status: %+v, %v; want %+v", got, err, want)
	}
	if got, err := broker.WaitChanges(t.Context(), workleasev1.WaitChangesRequest{}); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("wait: %+v, %v; want %+v", got, err, want)
	}
	failing := assistantBroker{client: &fakeLaneClient{err: fmt.Errorf("x: %w", worklocalbroker.ErrUnavailable)}}
	if got, err := failing.Status(t.Context(), workleasev1.StatusRequest{}); !errors.Is(err, worklocalbroker.ErrUnavailable) || !reflect.DeepEqual(got, workruntime.AssistantBrokerState{}) {
		t.Fatalf("failing status: %+v, %v; want the unavailable cause and no state", got, err)
	}
}

// openLaneStore opens a work store in a private directory for the lane tests.
func openLaneStore(t *testing.T) *worksqlite.Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "workcore")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := worksqlite.Open(t.Context(), dir, clock.NewSystem())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// Return a descriptor owned only by the receiving lane, like a descriptor
// inherited by a child. Passing r.Fd() itself leaves r's finalizer able to
// close an unrelated SQLite file or HTTP socket that later reuses the number.
func pipeWithSecret(t *testing.T, secret []byte) int {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	if _, err := w.Write(secret); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	fd, err := syscall.Dup(int(r.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	syscall.CloseOnExec(fd)
	return fd
}

// TestOpenAssistantLaneReadsTheSecretFromItsDescriptor checks that the lane is registered with the 32-byte secret of its
// inherited descriptor, and that a short secret registers nothing.
func TestOpenAssistantLaneReadsTheSecretFromItsDescriptor(t *testing.T) {
	store := openLaneStore(t)
	t.Setenv("WORKCORE_ASSISTANT_SOCKET", filepath.Join(t.TempDir(), "host.sock"))
	t.Setenv("WORKCORE_ASSISTANT_SECRET_FD", strconv.Itoa(pipeWithSecret(t, make([]byte, worklocalbroker.SecretBytes))))
	if err := openAssistantLane(store, time.Second, nil); err != nil {
		t.Fatalf("open lane: %v", err)
	}
	if assistantLaneOf(store) == nil {
		t.Fatal("the lane is not registered for its store")
	}

	short := openLaneStore(t)
	t.Setenv("WORKCORE_ASSISTANT_SECRET_FD", strconv.Itoa(pipeWithSecret(t, make([]byte, 5))))
	if err := openAssistantLane(short, time.Second, nil); err == nil || assistantLaneOf(short) != nil {
		t.Fatalf("short secret: %v; want refused and no lane", err)
	}
}
