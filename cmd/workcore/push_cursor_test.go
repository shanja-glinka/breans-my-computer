package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// malformedProjector answers every push with a confirmed position outside the journal, as a malformed answer of Core
// would, and it leases no site commands. It counts the pushes it receives.
type malformedProjector struct {
	pushes int
}

// PushEvents answers the push with a negative confirmed position.
func (p *malformedProjector) PushEvents(context.Context, string, []workstate.JournalEvent) (workstate.PushAnswer, error) {
	p.pushes++
	return workstate.PushAnswer{ConfirmedSeq: -1}, nil
}

// PollCommands leases nothing.
func (p *malformedProjector) PollCommands(context.Context, int) ([]workstate.SiteCommand, error) {
	return nil, nil
}

// AckCommand accepts every acknowledgement.
func (p *malformedProjector) AckCommand(context.Context, workstate.CommandAck) error { return nil }

// Rebind accepts every rebind.
func (p *malformedProjector) Rebind(context.Context, work.Work) error { return nil }

// TestMalformedCoreAnswerDoesNotStopThePushPass checks review B3b-machine F10 through the loop that runs the pushes: a
// negative confirmed position from Core is a remote failure of the work, so the pass returns no error, the stored
// position is left as it was, and the work is asked again on the next pass.
func TestMalformedCoreAnswerDoesNotStopThePushPass(t *testing.T) {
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
	w := work.Work{
		ID: "work-1", OwnerID: "owner", RepresentativeID: "alice",
		Participants:   []work.Participant{{ID: "alice", AgentID: "agent-a"}},
		ConfigRevision: "rev-1",
		Limits:         work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 3},
	}
	if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: w}); err != nil {
		t.Fatalf("register: %v", err)
	}
	proj := &malformedProjector{}
	push := workruntime.NewPushEvents(store, store, acceptingRegistrar{}, proj)
	logger := slog.New(slog.DiscardHandler)
	if err := pushAll(ctx, store, push, map[string]bool{}, logger); err != nil {
		t.Fatalf("a malformed answer stopped the push pass: %v", err)
	}
	if proj.pushes != 1 {
		t.Fatalf("pushes %d, want the one push of the registered work", proj.pushes)
	}
	status, err := store.Projection(ctx, w.ID)
	if err != nil || status.PushedSeq != 0 || status.State != workstate.ProjectionNone {
		t.Fatalf("projection after the malformed answer: %+v, %v; want the position unchanged", status, err)
	}
	if err := pushAll(ctx, store, push, map[string]bool{}, logger); err != nil || proj.pushes != 2 {
		t.Fatalf("the next pass: pushes %d, %v; want the work asked again", proj.pushes, err)
	}
}

// slowProjector answers the push of the slow work only after another work was pushed, as Core answers a push only after Messenger answered about
// the conversation of that work (IMPL-072 A8): it fails the slow push when no other push arrives within its wait.
type slowProjector struct {
	malformedProjector
	slow  string
	other chan struct{}
	once  sync.Once
	mu    sync.Mutex
	held  bool
}

// PushEvents holds the slow work until another work was pushed, and answers every push as a remote failure.
func (p *slowProjector) PushEvents(_ context.Context, workID string, _ []workstate.JournalEvent) (workstate.PushAnswer, error) {
	if workID != p.slow {
		p.once.Do(func() { close(p.other) })
		return workstate.PushAnswer{}, errors.New("core is away")
	}
	select {
	case <-p.other:
	case <-time.After(5 * time.Second):
		p.mu.Lock()
		p.held = true
		p.mu.Unlock()
	}
	return workstate.PushAnswer{}, errors.New("core is away")
}

// TestASlowPushDoesNotHoldTheOtherWorks (IMPL-072 A8, review a8-5 P2): one pass pushes the works side by side, so a push Core answers slowly (it
// waits for Messenger about the conversation of that work) does not hold the export of the other works of the computer.
func TestASlowPushDoesNotHoldTheOtherWorks(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod data dir: %v", err)
	}
	store, err := worksqlite.Open(ctx, dir, clock.NewSystem())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()
	for _, id := range []string{"work-1", "work-2"} {
		w := work.Work{
			ID: id, OwnerID: "owner", RepresentativeID: "alice",
			Participants:   []work.Participant{{ID: "alice", AgentID: "agent-a"}},
			ConfigRevision: "rev-1",
			Limits:         work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 3},
		}
		if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{CommandID: "register-" + id, Origin: threadcore.OriginSystem, Work: w}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	works, err := store.Works(ctx)
	if err != nil || len(works) != 2 {
		t.Fatalf("works %v, %v", works, err)
	}
	// The first work of the store is the slow one: pushed one after another, the second would wait for it.
	proj := &slowProjector{slow: works[0], other: make(chan struct{})}
	push := workruntime.NewPushEvents(store, store, acceptingRegistrar{}, proj)
	if err := pushAll(ctx, store, push, map[string]bool{}, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("the pass: %v", err)
	}
	if proj.held {
		t.Fatal("the slow push of one work held the push of the other")
	}
}
