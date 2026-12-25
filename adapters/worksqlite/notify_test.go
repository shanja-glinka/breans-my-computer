package worksqlite_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// notified reports whether ch received a value within a short wait.
func notified(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-time.After(50 * time.Millisecond):
		return false
	}
}

// TestCommitWithJournalAndOutboxNotifiesChanges checks design D9: a commit that wrote the journal and the outbox wakes the
// consumer of Changes once.
func TestCommitWithJournalAndOutboxNotifiesChanges(t *testing.T) {
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	changes := store.Changes()
	registerSample(t, store)
	if !notified(changes) {
		t.Fatal("a commit that wrote the journal and the outbox did not notify the consumer")
	}
	if notified(changes) {
		t.Fatal("one commit left more than one value for the consumer")
	}
}

// TestRollbackDoesNotNotifyChanges checks design D9: a transaction that fails and rolls back wakes nobody.
func TestRollbackDoesNotNotifyChanges(t *testing.T) {
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	changes := store.Changes()
	boom := func(work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return work.State{}, nil, nil, errors.New("boom")
	}
	if _, _, err := store.Apply(context.Background(), workID, "cmd-x", "fp-x", boom); err == nil {
		t.Fatal("a failing transition was applied")
	}
	if notified(changes) {
		t.Fatal("a rolled back transaction notified the consumer")
	}
}

func TestLocalFactoryNotifiesOnlyCommittedWorkCreationAndInvitation(t *testing.T) {
	ctx := t.Context()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	w := reconfigurable()
	w.LocalOnly = true
	if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{
		CommandID: "source", Origin: threadcore.OriginHuman, Work: w,
	}); err != nil {
		t.Fatal(err)
	}
	factory := workruntime.NewAgentPost(store)
	digest := sha256.Sum256([]byte("factory-scope"))
	if err := factory.Grant(ctx, workruntime.AgentPostGrantRequest{
		WorkID: w.ID, OwnerID: w.OwnerID, ParticipantID: "p1", DigestHex: hex.EncodeToString(digest[:]),
		CreateAgents: 2, CreateWorks: 1, InviteAgents: 1,
	}); err != nil {
		t.Fatal(err)
	}
	changes := store.Changes()
	create := func(req workruntime.AgentFactoryRequest) workstate.LocalFactoryReceipt {
		t.Helper()
		req.WorkID, req.ParticipantID, req.Credential = w.ID, "p1", digest
		out, err := factory.CreateLocal(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	agent := create(workruntime.AgentFactoryRequest{Kind: workstate.FactoryAgent, CommandID: "one", Name: "First"})
	peer := create(workruntime.AgentFactoryRequest{Kind: workstate.FactoryAgent, CommandID: "two", Name: "Second"})
	if notified(changes) {
		t.Fatal("only a factory receipt and agent definition committed, with no Work journal entry")
	}
	child := create(workruntime.AgentFactoryRequest{
		Kind: workstate.FactoryWork, CommandID: "child", AgentIDs: []string{agent.ID}, Representative: agent.ID,
	})
	if !notified(changes) {
		t.Fatal("local Work creation did not notify")
	}
	invite := workruntime.AgentFactoryRequest{
		Kind: workstate.FactoryInvite, CommandID: "invite", TargetWork: child.ID, TargetAgent: peer.ID, TargetRevision: "v1",
	}
	if receipt := create(invite); receipt.ConfigRevision == "v1" || !notified(changes) {
		t.Fatalf("local Work invitation did not commit and notify: %+v", receipt)
	}
	if receipt := create(invite); !receipt.Replayed || notified(changes) {
		t.Fatalf("factory replay notified: %+v", receipt)
	}
}

func TestReceiptAndSuppressedLocalCancelDoNotNotify(t *testing.T) {
	ctx := t.Context()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	w := reconfigurable()
	w.LocalOnly = true
	if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{
		CommandID: "local", Origin: threadcore.OriginHuman, Work: w,
	}); err != nil {
		t.Fatal(err)
	}
	changes, pushes := store.Changes(), store.PushChanges()
	for _, tc := range []struct {
		id       string
		outgoing []work.Outgoing
	}{
		{id: "receipt-only"},
		{id: "suppressed-cancel", outgoing: []work.Outgoing{{Kind: work.OutgoingCancel, WorkID: w.ID, ExecutionRequestID: "local-run"}}},
	} {
		receipt, _, err := store.Apply(ctx, w.ID, tc.id, tc.id, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s, nil, tc.outgoing, nil
		})
		if err != nil || !receipt.Applied || notified(changes) || notified(pushes) {
			t.Fatalf("%s: receipt %+v, error %v, want a quiet commit", tc.id, receipt, err)
		}
	}
}

func TestJournalWriteRolledBackBeforeCommitDoesNotNotify(t *testing.T) {
	ctx := t.Context()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	changes := store.Changes()
	w := reconfigurable()
	w.LocalOnly = true
	_, _, err := store.Apply(ctx, w.ID, "rollback", "rollback", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		next, events, out, err := s.RegisterWork(work.RegisterWorkInput{CommandRef: "rollback", Origin: threadcore.OriginHuman, Work: w})
		out = append(out, work.Outgoing{Kind: work.OutgoingExecute, WorkID: w.ID, ExecutionRequestID: "not-remote"})
		return next, events, out, err
	})
	if err == nil || !strings.Contains(err.Error(), "produced a remote outbox request") {
		t.Fatalf("the transaction did not fail after writing its journal: %v", err)
	}
	if _, err := store.Load(ctx, w.ID); !errors.Is(err, workstate.ErrUnknownWork) {
		t.Fatalf("registration survived rollback: %v", err)
	}
	if notified(changes) {
		t.Fatal("an uncommitted journal entry woke consumers")
	}
}
