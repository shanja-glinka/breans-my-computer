package worksqlite_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestOwnerPausedSurvivesARestartAndReachesThePayload (IMPL-069 item 2): the pause the owner commanded is stored with the
// progress of the cooperator, read back after a restart, and named in the payload of the event that carries the command; the
// resume clears it from both, and a payload without a pause keeps its old encoding.
func TestOwnerPausedSurvivesARestartAndReachesThePayload(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)

	paused := func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		next := s
		next.Progress = &work.CoopProgress{Paused: true, OwnerPaused: true}
		ev := work.Event{Seq: s.NextSeq, Kind: work.EventCooperatorPaused, CommandRef: "site:c1", Origin: threadcore.OriginHuman}
		next.NextSeq = s.NextSeq + 1
		return next, []work.Event{ev}, nil, nil
	}
	rec, _, err := store.Apply(ctx, workID, "site:c1", "fp-pause", paused)
	if err != nil || !rec.Applied {
		t.Fatalf("pause: %+v %v", rec, err)
	}
	events, err := store.JournalEvents(ctx, workID, rec.FirstSeq, 10)
	if err != nil || len(events) != 1 || events[0].Kind != string(work.EventCooperatorPaused) || events[0].CommandRef != "site:c1" ||
		!strings.Contains(string(events[0].Payload), `"ownerPaused":true`) || !strings.Contains(string(events[0].Payload), `"paused":true`) {
		t.Fatalf("journal of the pause = %+v, err %v", events, err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	st, err := store.Load(ctx, workID)
	if err != nil || st.Progress == nil || !reflect.DeepEqual(*st.Progress, work.CoopProgress{Paused: true, OwnerPaused: true}) {
		t.Fatalf("progress after the restart = %+v, err %v", st.Progress, err)
	}
	resumed := func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		next := s
		next.Progress = &work.CoopProgress{}
		ev := work.Event{Seq: s.NextSeq, Kind: work.EventCooperatorResumed, CommandRef: "site:c2", Origin: threadcore.OriginHuman}
		next.NextSeq = s.NextSeq + 1
		return next, []work.Event{ev}, nil, nil
	}
	rec, st, err = store.Apply(ctx, workID, "site:c2", "fp-resume", resumed)
	if err != nil || !rec.Applied || st.Progress == nil || st.Progress.Paused || st.Progress.OwnerPaused {
		t.Fatalf("resume: %+v %+v %v", rec, st.Progress, err)
	}
	events, err = store.JournalEvents(ctx, workID, rec.FirstSeq, 10)
	if err != nil || len(events) != 1 || strings.Contains(string(events[0].Payload), "ownerPaused") {
		t.Fatalf("journal of the resume = %+v, err %v", events, err)
	}
}

// TestEveryPausedProgressNamesItsReason (IMPL-069 item 2): the local core writes the reason of the pause on every progress it
// projects, from its state at that moment: the owner's pause outranks the others, an escalated episode is the review, and when a
// reconfiguration ends the episode while the pause stands the next progress names the idle turns again. A cooperator that runs
// names none.
func TestEveryPausedProgressNamesItsReason(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	defer closeStore(t, store)
	registerSample(t, store)

	steps := []struct {
		name     string
		progress work.CoopProgress
		want     string // the text that must be in the payload; "" means no reason member at all
	}{
		{"idle turns", work.CoopProgress{Paused: true, Idle: 2}, `"pauseReason":"no_progress"`},
		{"review", work.CoopProgress{Paused: true, Idle: 2, Escalated: true}, `"pauseReason":"review"`},
		{"episode ended by a reconfiguration", work.CoopProgress{Paused: true, Idle: 2}, `"pauseReason":"no_progress"`},
		{"owner over review", work.CoopProgress{Paused: true, Escalated: true, OwnerPaused: true}, `"pauseReason":"owner"`},
		{"running", work.CoopProgress{}, ""},
	}
	for i, step := range steps {
		progress := step.progress
		ref := "site:r" + string(rune('a'+i))
		rec, _, err := store.Apply(ctx, workID, ref, "fp-"+ref, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			next := s
			next.Progress = &progress
			ev := work.Event{Seq: s.NextSeq, Kind: work.EventCooperatorPaused, CommandRef: ref, Origin: threadcore.OriginHuman}
			next.NextSeq = s.NextSeq + 1
			return next, []work.Event{ev}, nil, nil
		})
		if err != nil || !rec.Applied {
			t.Fatalf("%s: %+v %v", step.name, rec, err)
		}
		events, err := store.JournalEvents(ctx, workID, rec.FirstSeq, 10)
		if err != nil || len(events) != 1 {
			t.Fatalf("%s: journal %+v %v", step.name, events, err)
		}
		payload := string(events[0].Payload)
		if step.want == "" && strings.Contains(payload, "pauseReason") || step.want != "" && !strings.Contains(payload, step.want) {
			t.Fatalf("%s: payload %s, want %q", step.name, payload, step.want)
		}
	}
}
