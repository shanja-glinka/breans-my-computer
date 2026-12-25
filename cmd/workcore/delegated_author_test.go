package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// authorProjector is a fake Core: it leases the prepared site commands once, records the acknowledgements and keeps the
// payloads of every pushed event, and it confirms what it received.
type authorProjector struct {
	leased []workstate.SiteCommand
	acks   []workstate.CommandAck
	pushed []workstate.JournalEvent
}

// PushEvents keeps the events and confirms the last one.
func (p *authorProjector) PushEvents(_ context.Context, _ string, events []workstate.JournalEvent) (workstate.PushAnswer, error) {
	p.pushed = append(p.pushed, events...)
	if len(events) == 0 {
		return workstate.PushAnswer{}, nil
	}
	return workstate.PushAnswer{ConfirmedSeq: events[len(events)-1].Seq}, nil
}

// PollCommands leases the prepared commands once.
func (p *authorProjector) PollCommands(context.Context, int) ([]workstate.SiteCommand, error) {
	out := p.leased
	p.leased = nil
	return out, nil
}

// AckCommand records the acknowledgement.
func (p *authorProjector) AckCommand(_ context.Context, ack workstate.CommandAck) error {
	p.acks = append(p.acks, ack)
	return nil
}

// Rebind accepts every rebind.
func (p *authorProjector) Rebind(context.Context, work.Work) error { return nil }

// TestDelegatedAuthorsReachTheProjectionOfTheWork checks D-114 end to end on the real store: two delegating people and
// the owner write into one work, and the payloads the host pushes to Core carry a different author for each message,
// the owner included; the delegated message is never recorded under the owner.
func TestDelegatedAuthorsReachTheProjectionOfTheWork(t *testing.T) {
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
	w := work.Work{
		ID: "work-1", OwnerID: "owner", RepresentativeID: "alice",
		Participants:   []work.Participant{{ID: "alice", AgentID: "agent-a"}},
		ConfigRevision: "rev-1",
		Limits:         work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 3},
	}
	if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: w}); err != nil {
		t.Fatalf("register: %v", err)
	}
	cmd := func(id, args string) workstate.SiteCommand {
		return workstate.SiteCommand{CommandID: id, WorkID: w.ID, Op: workbridgev1.OpAcceptMessage, Args: []byte(args), DeliveryCount: 1}
	}
	proj := &authorProjector{leased: []workstate.SiteCommand{
		cmd("c-1", `{"text":"from user one","authorId":"user-1"}`),
		cmd("c-2", `{"text":"from user two","authorId":"user-2"}`),
		cmd("c-3", `{"text":"from the owner"}`),
		cmd("c-4", `{"text":"from an agent","authorId":"agent-a"}`),
	}}
	out, err := workruntime.NewSiteCommands(store, store, proj).Execute(ctx, workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote != nil || len(proj.acks) != 4 {
		t.Fatalf("site commands: %+v, %v, acks %+v", out, err, proj.acks)
	}
	for i, want := range []string{workstate.AckAccepted, workstate.AckAccepted, workstate.AckAccepted, workstate.AckRefused} {
		if proj.acks[i].Outcome != want {
			t.Fatalf("ack %d is %+v, want outcome %v", i, proj.acks[i], want)
		}
	}
	push := workruntime.NewPushEvents(store, store, acceptingRegistrar{}, proj)
	if err := pushAll(ctx, store, push, map[string]bool{}, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("push: %v", err)
	}
	authors := map[string]string{}
	for _, e := range proj.pushed {
		var p workbridgev1.Payload
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			continue
		}
		for _, m := range p.Messages {
			authors[m.ID] = m.AuthorID
		}
	}
	want := map[string]string{"user-1": "", "user-2": "", "owner": ""}
	if len(authors) != 3 {
		t.Fatalf("projected messages %v, want three", authors)
	}
	for _, a := range authors {
		if _, ok := want[a]; !ok {
			t.Fatalf("projected authors %v, want user-1, user-2 and owner", authors)
		}
		delete(want, a)
	}
	if len(want) != 0 {
		t.Fatalf("projected authors %v miss %v", authors, want)
	}
}
