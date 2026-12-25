package worksqlite_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestScopedAgentPostAcrossAssemblyRevisions(t *testing.T) {
	ctx := t.Context()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	register := workruntime.NewRegisterWork(store)
	posts := workruntime.NewAgentPost(store)

	firstWork := reconfigurable()
	firstWork.Participants = append(firstWork.Participants, work.Participant{
		ID: "p2", AgentID: "recipient", Roles: []string{"worker"}, DefaultRole: "worker",
	})
	registerRevision := func(config work.Work, id string) {
		t.Helper()
		res, err := register.Execute(ctx, workruntime.RegisterWorkRequest{
			Work: config, CommandID: id, Origin: threadcore.OriginHuman, Reconfigure: true,
		})
		if err != nil || !res.Receipt.Applied {
			t.Fatalf("register %s: applied=%v, error=%v", config.ConfigRevision, res.Receipt.Applied, err)
		}
	}
	registerRevision(firstWork, "register-first")
	grant := func(name string) [32]byte {
		t.Helper()
		digest := sha256.Sum256([]byte(name))
		if err := posts.Grant(ctx, workruntime.AgentPostGrantRequest{
			WorkID: workID, OwnerID: firstWork.OwnerID, ParticipantID: "p1", DigestHex: hex.EncodeToString(digest[:]),
			Recipients: []string{"p2"}, ReadInbox: true,
		}); err != nil {
			t.Fatal(err)
		}
		return digest
	}
	post := func(digest [32]byte) (workstate.Receipt, error) {
		t.Helper()
		res, err := posts.Execute(ctx, workruntime.AgentPostRequest{
			WorkID: workID, ParticipantID: "p1", RecipientID: "p2", CommandID: "send-1",
			Credential: digest, Text: "Can you check this?",
		})
		return res.Receipt, err
	}
	original := grant("first agent")
	changes, pushes := store.Changes(), store.PushChanges()
	first, err := post(original)
	if err != nil || !first.Applied || first.Replayed {
		t.Fatalf("first agent's post: %+v, %v", first, err)
	}
	if !notified(changes) || !notified(pushes) {
		t.Fatal("the committed agent post did not wake the journal consumers")
	}
	rotated := grant("rotated first agent")
	if receipt, err := post(rotated); err != nil || !receipt.Replayed || receipt.FirstSeq != first.FirstSeq {
		t.Fatalf("same agent with a renewed grant: %+v, %v", receipt, err)
	}
	if notified(changes) || notified(pushes) {
		t.Fatal("replaying the post woke journal consumers")
	}

	secondWork := firstWork
	secondWork.ConfigRevision = "asm-2"
	secondWork.Participants = append([]work.Participant(nil), firstWork.Participants...)
	secondWork.Participants[0].AgentID = "replacement"
	registerRevision(secondWork, "register-second")
	if _, err := post(rotated); !errors.Is(err, workstate.ErrAgentPostUnauthorized) {
		t.Errorf("previous grant under replacement revision: %v", err)
	}
	registerRevision(firstWork, "register-original-again")
	if _, err := post(rotated); !errors.Is(err, workstate.ErrAgentPostUnauthorized) {
		t.Errorf("old grant came back after returning to its revision: %v", err)
	}
	if _, err := posts.ReadInbox(ctx, workID, "p1", rotated, 0, 5); !errors.Is(err, workstate.ErrAgentPostUnauthorized) {
		t.Errorf("old inbox grant came back after returning to its revision: %v", err)
	}
	returned := grant("returned first agent")
	if receipt, err := post(returned); err != nil || !receipt.Replayed || receipt.FirstSeq != first.FirstSeq {
		t.Errorf("original agent's command after a fresh grant: %+v, %v", receipt, err)
	}
	registerRevision(secondWork, "register-replacement-again")
	replacement := grant("replacement agent")
	if receipt, err := post(replacement); err != nil || !receipt.Applied || receipt.Replayed || receipt.FirstSeq <= first.FirstSeq {
		t.Errorf("replacement agent with the same command id and text: %+v, %v", receipt, err)
	}
}
