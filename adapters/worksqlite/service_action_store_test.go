package worksqlite_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestAServiceActionSurvivesARestart (IMPL-071 N31): the store writes the service action with the result and reads it back after
// a restart, so a baseline built from the stored state still marks the line.
func TestAServiceActionSurvivesARestart(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	want := sampleState()
	want.Attempts[0].Outcome = work.OutcomeSubmitted
	want.Attempts[0].Result = &work.Result{
		ItemID: want.Attempts[0].ItemID, AttemptID: want.Attempts[0].ID, SubmittedBy: want.Attempts[0].ParticipantID,
		Text: "Accepted part i2.", ServiceAction: "accepted_part",
	}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(want, nil, nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	got, err := store.Load(ctx, workID)
	if err != nil || len(got.Attempts) == 0 || !reflect.DeepEqual(got.Attempts[0].Result, want.Attempts[0].Result) {
		t.Fatalf("result after the restart = %+v, %v; want %+v", got.Attempts, err, want.Attempts[0].Result)
	}
}
