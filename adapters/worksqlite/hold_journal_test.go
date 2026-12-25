package worksqlite_test

import (
	"context"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestHoldReachesStateJournalAndPayload checks that the reason an executor holds an open attempt is stored with the item,
// written to the journal as its own event with the item in the payload, survives a reopen, and is gone from the state
// and from the payload of the event that releases it.
func TestHoldReachesStateJournalAndPayload(t *testing.T) {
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
	const detail = "capability_missing:mcp:devops:cron.list"
	hold := work.HoldAttemptInput{CommandRef: "hold-1", Origin: threadcore.OriginSystem, ExecutionRequestID: "ex-2", Detail: detail}
	rec, st, err := store.Apply(ctx, workID, "hold-1", "fp-hold", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.HoldAttempt(hold)
	})
	if err != nil || !rec.Applied {
		t.Fatalf("hold: %+v %v", rec, err)
	}
	if it, _ := st.Item("i1"); it.State != work.ItemRunning || it.WaitDetail != detail {
		t.Fatalf("item after the hold = %+v", it)
	}
	events, err := store.JournalEvents(ctx, workID, rec.FirstSeq, 10)
	if err != nil || len(events) != 1 || events[0].Kind != string(work.EventAttemptHeld) || events[0].ItemID != "i1" {
		t.Fatalf("journal = %+v, err %v", events, err)
	}
	if p := string(events[0].Payload); !strings.Contains(p, `"waitDetail":"`+detail+`"`) || !strings.Contains(p, `"state":"running"`) || !strings.Contains(p, `"waitReason":""`) {
		t.Fatalf("payload of the hold = %s", p)
	}
	closeStore(t, store)

	reopened := openStore(t, dir)
	defer closeStore(t, reopened)
	again, err := reopened.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if it, _ := again.Item("i1"); it.WaitDetail != detail || it.State != work.ItemRunning {
		t.Fatalf("item after the reopen = %+v, want the hold kept", it)
	}
	rel := work.HoldAttemptInput{CommandRef: "release-1", Origin: threadcore.OriginSystem, ExecutionRequestID: "ex-2"}
	rec, st, err = reopened.Apply(ctx, workID, "release-1", "fp-release", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.HoldAttempt(rel)
	})
	if err != nil || !rec.Applied {
		t.Fatalf("release: %+v %v", rec, err)
	}
	if it, _ := st.Item("i1"); it.WaitDetail != "" {
		t.Fatalf("item after the release = %+v", it)
	}
	events, err = reopened.JournalEvents(ctx, workID, rec.FirstSeq, 10)
	if err != nil || len(events) != 1 || events[0].Kind != string(work.EventAttemptReleased) || strings.Contains(string(events[0].Payload), "waitDetail") {
		t.Fatalf("journal of the release = %+v, err %v", events, err)
	}
}
