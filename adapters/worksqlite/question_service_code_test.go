package worksqlite_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestServiceCodeAndChoiceSurviveARestart keeps what the owner's questions and notes about a Telegram write need after a restart: a
// question that only one of its answers settles is still a choice, and a question and a peer message keep their service code (the word of
// the line and its values) that a client shows in its own words (IMPL-084).
func TestServiceCodeAndChoiceSurviveARestart(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := sampleState()
	want.Questions[0].Options = []work.QuestionOption{{Label: "Sent", Value: "sent"}, {Label: "Not sent", Value: "not_sent"}}
	want.Questions[0].Choice = true
	want.Questions[0].ServiceAction = "telegram_ask"
	want.Questions[0].ServiceParams = []work.ServiceParam{{Key: "peer", Value: "Анна"}}
	want.PeerMessages = append(want.PeerMessages, work.PeerMessage{
		ID: "progress-x", From: "p1", To: "owner", Kind: work.PeerNote, Text: "Telegram: sent to Анна (message 7).", ItemID: "i1", Seq: 10,
		ServiceAction: "telegram_sent", ServiceParams: []work.ServiceParam{{Key: "peer", Value: "Анна"}, {Key: "message_id", Value: "7"}},
	})
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, sampleEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	closeStore(t, store)
	reopened := openStore(t, dir)
	defer closeStore(t, reopened)
	got, err := reopened.Load(ctx, workID)
	if err != nil {
		t.Fatalf("load after reopen: %v", err)
	}
	if !reflect.DeepEqual(got.Questions, want.Questions) {
		t.Fatalf("questions after a restart:\n%+v\nwant\n%+v", got.Questions, want.Questions)
	}
	if !reflect.DeepEqual(got.PeerMessages, want.PeerMessages) {
		t.Fatalf("peer messages after a restart:\n%+v\nwant\n%+v", got.PeerMessages, want.PeerMessages)
	}
	if !got.Questions[0].Choice {
		t.Fatal("the question lost its choice after a restart")
	}
}
