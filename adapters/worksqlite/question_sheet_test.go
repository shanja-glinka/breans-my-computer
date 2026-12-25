package worksqlite_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const storedSheet = `{"button":"Ответить","title":"Уточнения","blocks":[{"kind":"question","id":"a","header":"A","text":"Вопрос?","type":"text","required":true}]}`

func TestQuestionRelaySheetSurvivesReopenBeforePublicProjection(t *testing.T) {
	ctx := t.Context()
	dir := dataDir(t)
	store := openStore(t, dir)
	waiting := sampleState()
	waiting.Questions[0].AddressedTo = "p1"
	waiting.Questions[0].Sheet = storedSheet
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(waiting, sampleEvents(), nil)); err != nil {
		t.Fatalf("record the internal question: %v", err)
	}
	closeStore(t, store)
	reopened := openStore(t, dir)
	defer closeStore(t, reopened)
	waiting, err := reopened.Load(ctx, workID)
	if err != nil || waiting.Questions[0].ToPerson || waiting.Questions[0].Sheet != storedSheet {
		t.Fatalf("recovered private form: %v %+v", err, waiting.Questions)
	}
	public := waiting.Questions[0]
	public.ID, public.ToPerson = "owner-question-1", true
	waiting.Questions = append(waiting.Questions, public)
	waiting.NextSeq++
	ev := []work.Event{{Seq: 12, Kind: work.EventQuestionAsked, ItemID: public.ItemID, CommandRef: "relay", Origin: threadcore.OriginSystem}}
	if _, _, err := reopened.Apply(ctx, workID, "relay", "relay-fingerprint", fixedTransition(waiting, ev, nil)); err != nil {
		t.Fatalf("record the owner relay: %v", err)
	}
	events, err := reopened.JournalEvents(ctx, workID, 10, 10)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]workbridgev1.PayloadQuestion{}
	for _, ev := range events {
		var payload workbridgev1.Payload
		if err := json.Unmarshal(ev.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		for _, q := range payload.Questions {
			byID[q.ID] = q
		}
	}
	if internal := byID["q1"]; internal.Text == nil || internal.ToPerson || len(internal.Sheet) != 0 {
		t.Fatalf("the internal wire question disclosed its form: %+v", internal)
	}
	if relayed := byID[public.ID]; !relayed.ToPerson || relayed.ItemID != public.ItemID || relayed.AskedBy != public.AskedBy ||
		string(relayed.Sheet) != storedSheet {
		t.Fatalf("the owner wire question did not carry its original form and actor: %+v", relayed)
	}
}

// TestQuestionSheetRoundTrip keeps the window a question opens (IMPL-078, D-183) through a write, a load and a reopen, and refuses a
// write that changes it: it is written once, with the question.
func TestQuestionSheetRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := sampleState()
	want.Questions[0].Sheet = storedSheet
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, sampleEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil || !reflect.DeepEqual(loaded, want) {
		t.Fatalf("load: %v\n%+v\nwant\n%+v", err, loaded.Questions, want.Questions)
	}
	closeStore(t, store)
	reopened := openStore(t, dir)
	defer closeStore(t, reopened)
	if again, err := reopened.Load(ctx, workID); err != nil || !reflect.DeepEqual(again.Questions, want.Questions) {
		t.Fatalf("reload: %v\n%+v", err, again.Questions)
	}
	// The answer is the one change a question takes; its window stays as it was.
	answered := want
	answered.Questions = append([]work.Question(nil), want.Questions...)
	answered.Questions[0].AnswerMessageID = "m-answer"
	answered.NextSeq = 13
	ev := []work.Event{{Seq: 12, Kind: work.EventItemContinued, ItemID: "i1", CommandRef: "cmd-2", Origin: threadcore.OriginSystem}}
	if _, _, err := reopened.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(answered, ev, nil)); err != nil {
		t.Fatalf("answer: %v", err)
	}
	if got, err := reopened.Load(ctx, workID); err != nil || got.Questions[0].Sheet != storedSheet || got.Questions[0].AnswerMessageID != "m-answer" {
		t.Fatalf("after the answer: %v %+v", err, got.Questions)
	}
	changed := answered
	changed.Questions = append([]work.Question(nil), answered.Questions...)
	changed.Questions[0].Sheet = `{"button":"x"}`
	changed.NextSeq = 14
	ev = []work.Event{{Seq: 13, Kind: work.EventItemContinued, ItemID: "i1", CommandRef: "cmd-3", Origin: threadcore.OriginSystem}}
	if _, _, err := reopened.Apply(ctx, workID, "cmd-3", "fp-3", fixedTransition(changed, ev, nil)); err == nil {
		t.Fatal("a change of the window of a stored question was accepted")
	}
}

// TestAQuestionWithoutAWindowLoadsAsBefore: a question that opens none, as every question of a database written before version 46,
// loads with none.
func TestAQuestionWithoutAWindowLoadsAsBefore(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	want := sampleState()
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil || loaded.Questions[0].Sheet != "" {
		t.Fatalf("load: %v %+v", err, loaded.Questions)
	}
}
