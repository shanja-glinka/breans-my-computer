package worksqlite_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestLocalFactoryAdmissionCrossesGrantsAndOwnersOnTheInstallation(t *testing.T) {
	ctx := t.Context()
	clk := &timerTestClock{at: testClock().at}
	store, err := worksqlite.Open(ctx, dataDir(t), clk)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, store)
	factory := workruntime.NewAgentPost(store)
	makeGrant := func(source, owner string) workruntime.AgentFactoryRequest {
		t.Helper()
		w := work.Work{
			ID: source, OwnerID: owner, ConfigRevision: "v1", RepresentativeID: "creator", LocalOnly: true,
			Participants: []work.Participant{{ID: "creator", AgentID: "creator-" + source, Roles: []string{"member"}, DefaultRole: "member"}},
			Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1},
		}
		if _, err := workruntime.NewRegisterWork(store).Execute(ctx, workruntime.RegisterWorkRequest{
			CommandID: "register", Origin: threadcore.OriginHuman, Work: w,
		}); err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256([]byte(source))
		if err := factory.Grant(ctx, workruntime.AgentPostGrantRequest{
			WorkID: source, OwnerID: owner, ParticipantID: "creator", DigestHex: hex.EncodeToString(digest[:]),
			CreateAgents: 1, CreateWorks: workstate.LocalWorkCreationsPerOwner + 2,
		}); err != nil {
			t.Fatal(err)
		}
		req := workruntime.AgentFactoryRequest{
			WorkID: source, ParticipantID: "creator", Credential: digest, Name: "Factory worker", Kind: workstate.FactoryAgent, CommandID: "new-member",
		}
		member, err := factory.CreateLocal(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		req.Kind, req.AgentIDs, req.Representative = workstate.FactoryWork, []string{member.ID}, member.ID
		return req
	}
	ownerAFirst := makeGrant("owner-a-first", "owner-a")
	ownerASecond := makeGrant("owner-a-second", "owner-a")
	ownerB := makeGrant("owner-b", "owner-b")
	ownerC := makeGrant("owner-c", "owner-c")

	for i := range workstate.LocalWorkCreationsPerOwner - 1 {
		req := ownerAFirst
		if i%2 == 1 {
			req = ownerASecond
		}
		req.CommandID = fmt.Sprintf("work-%d", i)
		if _, err := factory.CreateLocal(ctx, req); err != nil {
			t.Fatal(err)
		}
	}

	// Two source grants compete for the same final owner slot.
	results := make(chan error, 2)
	for _, req := range []workruntime.AgentFactoryRequest{ownerAFirst, ownerASecond} {
		go func(req workruntime.AgentFactoryRequest) {
			req.CommandID = "concurrent"
			_, err := factory.CreateLocal(ctx, req)
			results <- err
		}(req)
	}
	var approved, refused int
	for range 2 {
		err := <-results
		switch {
		case err == nil:
			approved++
		case errors.Is(err, workstate.ErrLocalFactoryLimit):
			refused++
		default:
			t.Fatal(err)
		}
	}
	if approved != 1 || refused != 1 {
		t.Fatalf("shared last slot admitted %d and refused %d", approved, refused)
	}
	for i := range workstate.LocalWorkCreationsPerOwner {
		req := ownerB
		req.CommandID = fmt.Sprintf("work-%d", i)
		if _, err := factory.CreateLocal(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	ownerC.CommandID = "blocked-on-host"
	if _, err := factory.CreateLocal(ctx, ownerC); !errors.Is(err, workstate.ErrLocalFactoryLimit) {
		t.Fatalf("a new owner bypassed the installation budget: %v", err)
	}
	ownerAFirst.CommandID = "work-0"
	if replay, err := factory.CreateLocal(ctx, ownerAFirst); err != nil || !replay.Replayed {
		t.Fatalf("replay did not recover its receipt at the cap: %+v, %v", replay, err)
	}
	if works, err := store.Works(context.Background()); err != nil || len(works) != 4+2*workstate.LocalWorkCreationsPerOwner {
		t.Fatalf("refused creation wrote a Work: %d, %v", len(works), err)
	}
	clk.at = clk.at.Add(workstate.LocalWorkCreationWindow + time.Millisecond)
	if _, err := factory.CreateLocal(ctx, ownerC); err != nil {
		t.Fatalf("the rolling installation limit did not expire: %v", err)
	}
}
