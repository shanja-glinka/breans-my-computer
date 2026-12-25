package workruntime

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// pagedJournal holds stored events of one work by sequence, and records what was read.
type pagedJournal struct {
	events []workstate.JournalEvent
	reads  [][2]int64
	err    error
}

// JournalEvents returns up to limit events with seq at least from, as the store does.
func (j *pagedJournal) JournalEvents(_ context.Context, _ string, from int64, limit int) ([]workstate.JournalEvent, error) {
	j.reads = append(j.reads, [2]int64{from, int64(limit)})
	if j.err != nil {
		return nil, j.err
	}
	var out []workstate.JournalEvent
	for _, e := range j.events {
		if e.Seq >= from && len(out) < limit {
			out = append(out, e)
		}
	}
	return out, nil
}

// TestScheduleGivesTheAmbientTheEventsOfItsRange is IMPL-067 F-024 (A) on the host: before a schedule the runtime reads a page
// of the journal for the observation that may start, from the event after the start of its range, and drops what lies past
// its end; the layer of the ambient lists them and the snapshot keeps where it stopped. A journal that cannot be read fails
// the schedule and starts nothing.
func TestScheduleGivesTheAmbientTheEventsOfItsRange(t *testing.T) {
	r, exec := observingRig(t)
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionObserve, Text: "is g1 on track?", ItemID: "g1", SinceSeq: 2})); err != nil {
		t.Fatal(err)
	}
	obs := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.Kind == work.ItemKindObservation })[0]
	upTo := obs.AcceptedSeq - 1
	j := &pagedJournal{}
	for seq := int64(1); seq <= obs.AcceptedSeq+3; seq++ {
		j.events = append(j.events, workstate.JournalEvent{Seq: seq, Kind: string(work.EventItemAccepted), Origin: string(threadcore.OriginHuman), At: "2026-11-05T10:00:00Z"})
	}

	failing := &pagedJournal{err: errors.New("disk")}
	r.sched.WithJournal(failing)
	if _, err := r.sched.Execute(context.Background(), ScheduleRequest{WorkID: testWorkID, Origin: threadcore.OriginSystem}); err == nil || !strings.Contains(err.Error(), "disk") {
		t.Fatalf("a journal that cannot be read: %v", err)
	}
	if got := r.item(t, obs.ID); got.State != work.ItemReady {
		t.Fatalf("the observation is %s after a failed schedule", got.State)
	}

	r.sched.WithJournal(j)
	r.schedule(t)
	if len(j.reads) != 1 || j.reads[0] != [2]int64{3, work.ObservePageEvents} {
		t.Fatalf("reads = %v, want one from 3", j.reads)
	}
	snap, _ := r.st.states[testWorkID].AttemptSnapshot(r.execOf(t, obs.ID))
	if snap.EventsUpTo != upTo {
		t.Fatalf("the layer lists up to %d, want %d", snap.EventsUpTo, upTo)
	}
	if !strings.Contains(snap.Context, "- event 3: item_accepted") || strings.Contains(snap.Context, "- event 2:") ||
		strings.Contains(snap.Context, "- event "+strconv.FormatInt(upTo+1, 10)+":") || !strings.Contains(snap.Context, "these are all the events of the range") {
		t.Fatalf("the layer of the ambient:\n%s", snap.Context)
	}
}
