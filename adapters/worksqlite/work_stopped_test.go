package worksqlite_test

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestAStoppedWorkStaysStoppedAfterARestart (IMPL-072, P9; review of the stop of a work): the owner stops the whole work through the store, the
// store is closed and opened again, and the loaded work is still stopped at the sequence of its event work_stopped: a message is refused with
// work_stopped and a tick starts nothing. A work that runs loads with no stop.
func TestAStoppedWorkStaysStoppedAfterARestart(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	if st, err := store.Load(ctx, workID); err != nil || st.Stopped() {
		t.Fatalf("a running work loads stopped: %v", err)
	}
	rec, stopped, err := store.Apply(ctx, workID, "site:stop", "fp-stop", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.StopWork(work.StopWorkInput{CommandRef: "site:stop", Origin: threadcore.OriginHuman, ActorID: s.Work.OwnerID})
	})
	if err != nil || !rec.Applied || !stopped.Stopped() {
		t.Fatalf("stop: %+v %v", rec, err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	st, err := store.Load(ctx, workID)
	if err != nil || !st.Stopped() || st.StoppedSeq != stopped.StoppedSeq || st.StoppedSeq != rec.FirstSeq {
		t.Fatalf("after the restart the stop is %d (want %d, first event %d), err %v", st.StoppedSeq, stopped.StoppedSeq, rec.FirstSeq, err)
	}
	if _, _, _, err := st.AcceptMessage(work.AcceptMessageInput{
		CommandRef: "msg-late", Origin: threadcore.OriginHuman, ItemID: "late", MessageID: "m-late",
		AuthorID: st.Work.OwnerID, Text: "more",
	}); work.RefusalCode(err) != work.CodeWorkStopped {
		t.Fatalf("a message to the stopped work after the restart: %v", err)
	}
	if _, _, started, err := st.Schedule(work.ScheduleInput{CommandRef: "sched", Origin: threadcore.OriginSystem, NowMs: 1}); err != nil || len(started) != 0 {
		t.Fatalf("a schedule of the stopped work after the restart started %+v (%v)", started, err)
	}
}
