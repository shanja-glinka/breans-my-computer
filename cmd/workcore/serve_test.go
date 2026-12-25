package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// unreachableExecutor accepts every start, and every status or cancel call fails, as a bridge does while its
// Orchestrator is down. It counts the status calls it receives.
type unreachableExecutor struct {
	statusCalls int
}

// Start accepts the request and reports it running.
func (e *unreachableExecutor) Start(_ context.Context, req work.Outgoing) (workstate.ExecutionReport, error) {
	return workstate.ExecutionReport{ExecutionRequestID: req.ExecutionRequestID, Status: workstate.ExecutionRunning}, nil
}

// Status fails, as an unreachable executor does.
func (e *unreachableExecutor) Status(context.Context, string) (workstate.ExecutionReport, error) {
	e.statusCalls++
	return workstate.ExecutionReport{}, errors.New("orchestrator unreachable")
}

// Cancel fails, as an unreachable executor does.
func (e *unreachableExecutor) Cancel(context.Context, string) (workstate.ExecutionReport, error) {
	return workstate.ExecutionReport{}, errors.New("orchestrator unreachable")
}

// acceptingRegistrar confirms every registration.
type acceptingRegistrar struct{}

// Register confirms the registration of any work.
func (acceptingRegistrar) Register(context.Context, work.Work) error { return nil }

// TestRemoteFailureDoesNotStopTheScheduler checks B3-22 through the wiring of the scheduler: with the executor
// unreachable, the scheduler recovers and keeps asking the accepted attempt on its ticks, and it returns without an
// error only when its context ends. A failed executor call never stops the scheduler or the socket beside it.
func TestRemoteFailureDoesNotStopTheScheduler(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	// The store refuses a data directory other users can read; t.TempDir is 0755.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod data dir: %v", err)
	}
	store, err := worksqlite.Open(ctx, dir, clock.NewSystem())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()
	reg := acceptingRegistrar{}
	exec := &unreachableExecutor{}
	deliver := workruntime.NewDeliver(store, store, reg, exec, workruntime.NewRecordResult(store))

	w := work.Work{
		ID: "work-1", OwnerID: "owner", RepresentativeID: "alice",
		Participants:   []work.Participant{{ID: "alice", AgentID: "agent-a"}},
		ConfigRevision: "rev-1",
		Limits:         work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 3},
	}
	if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: w}); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, err := deliver.Execute(ctx); err != nil {
		t.Fatalf("confirm registration: %v", err)
	}
	accept := work.AcceptMessageInput{ItemID: "item-1", MessageID: "msg-1", AuthorID: "human", Text: "write", AddressedTo: "alice"}
	if _, err := workruntime.NewCommand(store).Execute(ctx, workruntime.CommandRequest{WorkID: "work-1", CommandID: "accept-1", Actor: "human", Origin: threadcore.OriginHuman, Op: accept}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if _, err := testSchedule(store).Execute(ctx, workruntime.ScheduleRequest{WorkID: "work-1", Origin: threadcore.OriginSystem}); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	if res, err := deliver.Execute(ctx); err != nil || res.Acked != 1 {
		t.Fatalf("deliver the execute: acked %d, err %v", res.Acked, err)
	}

	cfg := config.WorkCoreConfig{ScheduleInterval: 5 * time.Millisecond, DeliverInterval: 5 * time.Millisecond, ReconcileInterval: 5 * time.Millisecond}
	runCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	logger := slog.New(slog.DiscardHandler)
	if err := runScheduler(runCtx, store, withCoreRoutes(store, exec), reg, cfg, logger); err != nil {
		t.Fatalf("the scheduler stopped on a remote failure: %v", err)
	}
	if exec.statusCalls < 2 {
		t.Fatalf("the accepted attempt was asked %d times, want the retries on the later ticks", exec.statusCalls)
	}
}
