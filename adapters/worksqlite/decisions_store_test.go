package worksqlite_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestDecisionsFlagIsSetByItsOwnStatement (IMPL-071, D-147): SetDecisions records that Core announced work_decisions_v1 for the work, which makes the
// schema of its cooperator coop3; a repeat changes nothing, a call without a work is refused, and it survives a reopen of the database.
func TestDecisionsFlagIsSetByItsOwnStatement(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	if st, _ := store.Load(ctx, workID); st.Work.Decisions {
		t.Fatal("a new work has the journal of Core")
	}
	for range 2 {
		if err := store.SetDecisions(ctx, workID); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetDecisions(ctx, ""); err == nil {
		t.Fatal("SetDecisions without a work id")
	}
	closeStore(t, store)
	reopened := openStore(t, dir)
	defer closeStore(t, reopened)
	if st, _ := reopened.Load(ctx, workID); !st.Work.Decisions {
		t.Fatal("the announcement did not survive")
	}
}

// TestTheJournalOfDecisionsSurvivesTheStore (IMPL-071, D-147): entries are written in order, an entry is removed in place and stays in the history, the
// whole list reads back after a restart, and a change of an entry that is written once, a return from removal and the loss of an entry are refused.
func TestTheJournalOfDecisionsSurvivesTheStore(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	st, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Decisions) != 0 {
		t.Fatalf("a sample with no journal loaded %+v", st.Decisions)
	}
	first := st
	first.Decisions = []work.Decision{
		{ID: "d1", Text: "No third-party libraries.", SourceMessageID: "m1", AtMs: 1_000},
		{ID: "d2", Text: "Отчёты по-русски.", AtMs: 1_100, Inherited: true},
	}
	first.NextSeq = st.NextSeq + 1
	ev := func(seq int64) []work.Event {
		return []work.Event{{Seq: seq, Kind: work.EventDecisionsRevised, CommandRef: "cmd-d", Origin: threadcore.OriginAgent}}
	}
	if _, _, err := store.Apply(ctx, workID, "cmd-d1", "fp-d1", fixedTransition(first, ev(st.NextSeq), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	second := first
	second.Decisions = append([]work.Decision(nil), first.Decisions...)
	second.Decisions[0].Removed, second.Decisions[0].RemovedAtMs = true, 2_000
	second.Decisions = append(second.Decisions, work.Decision{ID: "d3", Text: "Keep the branch name.", AtMs: 2_000})
	second.NextSeq = first.NextSeq + 1
	if _, _, err := store.Apply(ctx, workID, "cmd-d2", "fp-d2", fixedTransition(second, ev(first.NextSeq), nil)); err != nil {
		t.Fatalf("revision: %v", err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	got, err := store.Load(ctx, workID)
	if err != nil || !reflect.DeepEqual(got.Decisions, second.Decisions) {
		t.Fatalf("decisions after the restart = %+v (%v), want %+v", got.Decisions, err, second.Decisions)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM work_decisions WHERE removed = 0"); n != 2 {
		t.Fatalf("%d active rows, want 2", n)
	}

	bad := map[string]func(*work.State){
		"a changed text":        func(s *work.State) { s.Decisions[1].Text = "changed" },
		"a changed time":        func(s *work.State) { s.Decisions[1].AtMs = 5 },
		"a return from removal": func(s *work.State) { s.Decisions[0].Removed = false },
		"a lost entry":          func(s *work.State) { s.Decisions = s.Decisions[:2] },
	}
	for name, mutate := range bad {
		next := got
		next.Decisions = append([]work.Decision(nil), got.Decisions...)
		mutate(&next)
		next.NextSeq = got.NextSeq + 1
		if _, _, err := store.Apply(ctx, workID, "cmd-bad-"+name, "fp-"+name, fixedTransition(next, ev(got.NextSeq), nil)); err == nil {
			t.Errorf("%s was written", name)
		}
	}
	if again, err := store.Load(ctx, workID); err != nil || !reflect.DeepEqual(again.Decisions, second.Decisions) {
		t.Fatalf("a refused command changed the journal: %+v (%v)", again.Decisions, err)
	}
}
