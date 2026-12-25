package worksqlite_test

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestProviderLimitSurvivesAReopen is OQ-34 at the store: the hold of the work for the provider limit, the uncounted unknown
// effect of the attempt and its reason survive a restart of the local core, and the owner's not_happened after the
// restart ends the attempt as limited without spending an attempt, which a further reopen keeps.
func TestProviderLimitSurvivesAReopen(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)

	running := sampleState()
	running.Items[0].State = work.ItemRunning
	running.Items[0].Generation = 3
	running.Attempts[1].Outcome = work.OutcomeOpen
	running.Attempts[1].Result = nil
	running.Attempts[1].Generation = 3
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(running, sampleEvents(), nil)); err != nil {
		t.Fatalf("register: %v", err)
	}
	const reason = "provider_limit:2026-11-05T15:40:00Z"
	const until, now = int64(1_793_893_200_000), int64(1_793_892_600_000)
	limit := work.LimitAttemptInput{CommandRef: "limit-1", Origin: threadcore.OriginAgent, ExecutionRequestID: "ex-2", Reason: reason, UntilMs: until, NowMs: now}
	rec, _, err := store.Apply(ctx, workID, "limit-1", "fp-limit", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.LimitAttempt(limit)
	})
	if err != nil || !rec.Applied {
		t.Fatalf("limit: %+v %v", rec, err)
	}
	closeStore(t, store)

	reopened := openStore(t, dir)
	st, err := reopened.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Hold == nil || st.Hold.Reason != work.WorkHoldProviderLimit || st.Hold.UntilMs != until {
		t.Fatalf("hold after the reopen = %+v", st.Hold)
	}
	it, _ := st.Item("i1")
	if it.State != work.ItemWaiting || it.WaitReason != work.WaitExecutor || it.Attempts != 2 || it.FailureReason != reason {
		t.Fatalf("item after the reopen = %+v", it)
	}
	rc := work.ReconcileInput{CommandRef: "rec-1", Origin: threadcore.OriginHuman, ItemID: "i1", ExecutionRequestID: "ex-2", ActorID: "owner", Finding: work.FindingNotHappened}
	rec, _, err = reopened.Apply(ctx, workID, "rec-1", "fp-rec", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.Reconcile(rc)
	})
	if err != nil || !rec.Applied {
		t.Fatalf("reconcile: %+v %v", rec, err)
	}
	closeStore(t, reopened)

	again := openStore(t, dir)
	defer closeStore(t, again)
	st, err = again.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	it, _ = st.Item("i1")
	var outcome work.AttemptOutcome
	for _, a := range st.Attempts {
		if a.ExecutionRequestID == "ex-2" {
			outcome = a.Outcome
		}
	}
	if outcome != work.OutcomeLimited || it.State != work.ItemReady || it.Attempts != 2 || it.FailureReason != reason {
		t.Fatalf("after not_happened and a reopen: outcome %q item %+v, want limited and ready without a spent attempt", outcome, it)
	}
}
