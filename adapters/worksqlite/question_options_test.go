package worksqlite_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestQuestionOptionsRoundTrip keeps the answers a question offers through a write, a load and a reopen (IMPL-070 B9, D-131), and
// refuses a write that changes them: they are written once, with the question.
func TestQuestionOptionsRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := sampleState()
	want.Questions[0].Options = []work.QuestionOption{{Label: "Yes", Value: "Yes, go on."}, {Label: "Не нужно", Value: "Нет, остановись.\nИ ничего не меняй."}}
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
	// The answer is the one change a question takes; its offers stay as they were.
	answered := want
	answered.Questions = append([]work.Question(nil), want.Questions...)
	answered.Questions[0].AnswerMessageID = "m-answer"
	answered.NextSeq = 13
	ev := []work.Event{{Seq: 12, Kind: work.EventItemContinued, ItemID: "i1", CommandRef: "cmd-2", Origin: threadcore.OriginSystem}}
	if _, _, err := reopened.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(answered, ev, nil)); err != nil {
		t.Fatalf("answer: %v", err)
	}
	if got, err := reopened.Load(ctx, workID); err != nil || !reflect.DeepEqual(got.Questions[0].Options, want.Questions[0].Options) || got.Questions[0].AnswerMessageID != "m-answer" {
		t.Fatalf("after the answer: %v %+v", err, got.Questions)
	}
	changed := answered
	changed.Questions = append([]work.Question(nil), answered.Questions...)
	changed.Questions[0].Options = []work.QuestionOption{{Label: "Other", Value: "x"}}
	changed.NextSeq = 14
	ev = []work.Event{{Seq: 13, Kind: work.EventItemContinued, ItemID: "i1", CommandRef: "cmd-3", Origin: threadcore.OriginSystem}}
	if _, _, err := reopened.Apply(ctx, workID, "cmd-3", "fp-3", fixedTransition(changed, ev, nil)); err == nil {
		t.Fatal("a change of the offers of a stored question was accepted")
	}
}

// TestAQuestionWithoutOptionsLoadsAsBefore: a question that offers nothing, as every question of a database written before
// version 20, loads with no offers.
func TestAQuestionWithoutOptionsLoadsAsBefore(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	want := sampleState()
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil || loaded.Questions[0].Options != nil {
		t.Fatalf("load: %v %+v", err, loaded.Questions)
	}
}
