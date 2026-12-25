package worksqlite_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestSignalsHoldAndProgressSurviveAReload (10E-3): the failure reason of an attempt (S1 compares it after a restart), the time
// a question was asked at, the signals, the hold of the work and the progress of the cooperator are written with the command
// and read back after the store is opened again; the end of a hold deletes its row, and a signal is written once.
func TestSignalsHoldAndProgressSurviveAReload(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	st, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}

	next := st
	next.Attempts = append([]work.Attempt(nil), st.Attempts...)
	next.Attempts[2].Outcome, next.Attempts[2].FailureReason = work.OutcomeFailed, "tool crashed"
	next.Questions = append(append([]work.Question(nil), st.Questions...), work.Question{ID: "q3", ItemID: "i1", AskedBy: "p1", Text: "who?", AddressedTo: "p2", Seq: 12, AskedAtMs: 1_700_000})
	next.Signals = []work.Signal{
		{ID: "sig:12.0", Kind: work.SignalRepeatedFailure, ItemID: "i2", BasisSeq: 11, To: "p1", Detail: "tool crashed", Seq: 12},
		{ID: "sig:12.1", Kind: work.SignalWorkHeld, BasisSeq: 12, Detail: work.WorkHoldLimits, Seq: 12},
	}
	next.Hold = &work.WorkHold{Reason: work.WorkHoldLimits, UntilMs: 5_000_000, Seq: 12}
	next.Progress = &work.CoopProgress{Idle: 2, Paused: true, Kinds: []work.SignalKind{work.SignalNoProgress, work.SignalOverdue}, LastAttempt: "a3"}
	next.NextSeq = 14
	evs := []work.Event{
		{Seq: 12, Kind: work.EventWorkHeld, CommandRef: "cmd-2", Origin: threadcore.OriginSystem},
		{Seq: 13, Kind: work.EventSignalRaised, CommandRef: "cmd-2", Origin: threadcore.OriginSystem},
	}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(next, evs, nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	got, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Attempts[2].FailureReason != "tool crashed" || got.Attempts[2].Outcome != work.OutcomeFailed {
		t.Fatalf("attempt = %+v, want the failure reason kept", got.Attempts[2])
	}
	if q := got.Questions[2]; q.AskedAtMs != 1_700_000 || q.Seq != 12 {
		t.Fatalf("question = %+v, want the time it was asked at", q)
	}
	if !reflect.DeepEqual(got.Signals, next.Signals) || !reflect.DeepEqual(got.Hold, next.Hold) || !reflect.DeepEqual(got.Progress, next.Progress) {
		t.Fatalf("signals %+v, hold %+v, progress %+v; want %+v, %+v, %+v", got.Signals, got.Hold, got.Progress, next.Signals, next.Hold, next.Progress)
	}

	// The hold ends, a signal is added and the progress moves: the row of the hold goes, the others change.
	after := got
	after.Hold = nil
	after.Signals = append(append([]work.Signal(nil), got.Signals...), work.Signal{ID: "sig:14.0", Kind: work.SignalOverdue, ItemID: "i2", BasisSeq: 14, Detail: work.SignalDetailWait, Seq: 14})
	after.Progress = &work.CoopProgress{LastAttempt: "a4"}
	after.NextSeq = 16
	evs = []work.Event{
		{Seq: 14, Kind: work.EventWorkReleased, CommandRef: "cmd-3", Origin: threadcore.OriginSystem},
		{Seq: 15, Kind: work.EventSignalRaised, CommandRef: "cmd-3", Origin: threadcore.OriginSystem},
	}
	if _, _, err := store.Apply(ctx, workID, "cmd-3", "fp-3", fixedTransition(after, evs, nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	again, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if again.Hold != nil || len(again.Signals) != 3 || again.Signals[2].ID != "sig:14.0" || !reflect.DeepEqual(again.Progress, after.Progress) {
		t.Fatalf("after: hold %+v, signals %+v, progress %+v", again.Hold, again.Signals, again.Progress)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM work_hold"); n != 0 {
		t.Fatalf("%d hold rows after the end of the hold", n)
	}

	// A signal is written once: a changed one, and a removed one, are refused and write nothing.
	for name, mutate := range map[string]func(*work.State){
		"a changed signal": func(s *work.State) {
			s.Signals = append([]work.Signal(nil), s.Signals...)
			s.Signals[0].Detail = "other"
		},
		"a removed signal": func(s *work.State) { s.Signals = s.Signals[:1] },
	} {
		bad := again
		bad.NextSeq = 17
		mutate(&bad)
		ev := []work.Event{{Seq: 16, Kind: work.EventSignalRaised, CommandRef: "cmd-4", Origin: threadcore.OriginSystem}}
		if _, _, err := store.Apply(ctx, workID, "cmd-4-"+name, "fp", fixedTransition(bad, ev, nil)); err == nil {
			t.Errorf("%s was written", name)
		}
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM signals"); n != 3 {
		t.Fatalf("%d signal rows, want 3", n)
	}
}

// TestADatabaseOfVersionSevenHasNoSignals: the work of version 7 loads with no signal, no hold and no progress, and takes
// them from its next command; the tables of the step exist and are empty.
func TestADatabaseOfVersionSevenHasNoSignals(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	versionSevenDatabase(t, dir)
	store := openStore(t, dir)
	defer closeStore(t, store)
	st, err := store.Load(ctx, "w7")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Signals) != 0 || st.Hold != nil || st.Progress != nil {
		t.Fatalf("signals %+v, hold %+v, progress %+v on a database of version 7", st.Signals, st.Hold, st.Progress)
	}
	for _, table := range []string{"signals", "work_hold", "work_progress"} {
		if n := countRows(t, dir, "SELECT COUNT(*) FROM "+table); n != 0 {
			t.Fatalf("table %s has %d rows after the migration", table, n)
		}
	}
	next := st
	next.Hold = &work.WorkHold{Reason: work.WorkHoldLimits, UntilMs: 9, Seq: 5}
	next.Signals = []work.Signal{{ID: "sig:5.0", Kind: work.SignalWorkHeld, BasisSeq: 5, Seq: 5}}
	next.NextSeq = 6
	ev := []work.Event{{Seq: 5, Kind: work.EventWorkHeld, CommandRef: "c", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, "w7", "cmd-7", "fp", fixedTransition(next, ev, nil)); err != nil {
		t.Fatalf("first command after the migration: %v", err)
	}
	if again, _ := store.Load(ctx, "w7"); again.Hold == nil || len(again.Signals) != 1 {
		t.Fatalf("hold %+v, signals %+v", again.Hold, again.Signals)
	}
}

// TestAProgressChangeWithoutEventsIsStored (F8): a command whose only change is the progress of the cooperator, an idle turn or
// the end of a pause, writes no event and still stores the new progress, which a reload reads.
func TestAProgressChangeWithoutEventsIsStored(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	st, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []*work.CoopProgress{
		{Idle: 1, LastAttempt: "a3"},
		{Idle: 3, Paused: true, Kinds: []work.SignalKind{work.SignalOverdue}, LastAttempt: "a4"},
		{},
	} {
		next := st
		next.Progress = want
		cmd := "cmd-progress-" + string(rune('a'+i))
		rec, _, err := store.Apply(ctx, workID, cmd, "fp-"+cmd, fixedTransition(next, nil, nil))
		if err != nil || !rec.Applied || rec.LastSeq != 0 {
			t.Fatalf("%s: receipt %+v, err %v, want applied with no event", cmd, rec, err)
		}
		st = next
	}
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	got, err := store.Load(ctx, workID)
	if err != nil || got.Progress == nil || !reflect.DeepEqual(*got.Progress, work.CoopProgress{}) {
		t.Fatalf("progress after reload = %+v (%v), want the last one, empty", got.Progress, err)
	}
}
