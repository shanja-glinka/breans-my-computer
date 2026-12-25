package worksqlite_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The queue mark of a task posted to a role and the claim wait of the work survive in the local store (IMPL-070, D-126): a
// reload that lost them would bring a queued task back as a plain accepted item that nobody is ever handed.

const queuedItemID = "q1"

// queuedState returns the sample state with a task of the role "builder" that waits in the queue since 5000 ms, and the two
// members of the work holding that role.
func queuedState() work.State {
	st := sampleState()
	st.Work.Participants[0].Roles = []string{"builder"}
	st.Work.Participants[1].Roles = []string{"builder"}
	st.Work.Limits.ClaimWaitMs = 90_000
	st.Items = append(st.Items, work.Item{
		ID: queuedItemID, WorkID: workID, AuthorID: "owner", LeadID: "p1", Goal: "queued goal", Role: "builder",
		State: work.ItemAccepted, Revision: 1, AcceptedSeq: 12, QueueRole: "builder", QueuedAtMs: 5_000,
	})
	st.NextSeq = 13
	return st
}

// queuedEvents returns the journal events that lead from sequence 10 to queuedState.
func queuedEvents() []work.Event {
	return append(sampleEvents(),
		work.Event{Seq: 12, Kind: work.EventItemQueued, ItemID: queuedItemID, CommandRef: "cmd-1", Origin: threadcore.OriginAgent})
}

func queuedItem(t *testing.T, st work.State) work.Item {
	t.Helper()
	it, ok := st.Item(queuedItemID)
	if !ok {
		t.Fatalf("item %q is missing", queuedItemID)
	}
	return it
}

// TestQueuedTaskSurvivesAReopenAndIsHandedOut: the mark and the time come back after the store is closed and opened, and the
// next schedule hands the task to its free holder without a model turn; the hand-out clears both columns for good.
func TestQueuedTaskSurvivesAReopenAndIsHandedOut(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(queuedState(), queuedEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if it := queuedItem(t, loaded); it.QueueRole != "builder" || it.QueuedAtMs != 5_000 || it.State != work.ItemAccepted || it.AssigneeID != "" {
		t.Fatalf("queued item after a reopen = %+v", it)
	}
	if loaded.Work.Limits.ClaimWaitMs != 90_000 {
		t.Fatalf("claim wait after a reopen = %d, want 90000", loaded.Work.Limits.ClaimWaitMs)
	}

	next, evs, outs, err := loaded.Schedule(work.ScheduleInput{CommandRef: "sched-1", Origin: threadcore.OriginSystem, NowMs: 6_000})
	if err != nil || len(outs) != 0 {
		t.Fatalf("schedule: outs=%v err=%v", outs, err)
	}
	var assigned bool
	for _, e := range evs {
		assigned = assigned || (e.Kind == work.EventItemAssigned && e.ItemID == queuedItemID)
	}
	if got := queuedItem(t, next); !assigned || got.AssigneeID != "p1" || got.State != work.ItemReady || got.QueueRole != "" || got.QueuedAtMs != 0 {
		t.Fatalf("handed out item = %+v (assigned event %v)", got, assigned)
	}
	if _, _, err := store.Apply(ctx, workID, "sched-1", "fp-sched", fixedTransition(next, evs, outs)); err != nil {
		t.Fatalf("apply the hand-out: %v", err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	again, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if it := queuedItem(t, again); it.AssigneeID != "p1" || it.State != work.ItemReady || it.QueueRole != "" || it.QueuedAtMs != 0 {
		t.Fatalf("item after the hand-out and a reopen = %+v", it)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM items WHERE queue_role <> '' OR queued_at_ms <> 0"); n != 0 {
		t.Fatalf("%d item rows still hold a queue mark after the hand-out", n)
	}
}

// TestStopClearsTheQueueMarkInTheStore: the owner stops a queued task, and the columns are rewritten empty.
func TestStopClearsTheQueueMarkInTheStore(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(queuedState(), queuedEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM items WHERE id = 'q1' AND queue_role = 'builder' AND queued_at_ms = 5000"); n != 1 {
		t.Fatalf("the queue mark is not in the columns (%d rows)", n)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	next, evs, outs, err := loaded.Stop(work.StopInput{CommandRef: "stop-1", Origin: threadcore.OriginHuman, ItemID: queuedItemID, ActorID: "owner"})
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if _, _, err := store.Apply(ctx, workID, "stop-1", "fp-stop", fixedTransition(next, evs, outs)); err != nil {
		t.Fatalf("apply the stop: %v", err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	again, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if it := queuedItem(t, again); it.State != work.ItemStopped || it.QueueRole != "" || it.QueuedAtMs != 0 {
		t.Fatalf("stopped item after a reopen = %+v", it)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM items WHERE queue_role <> '' OR queued_at_ms <> 0"); n != 0 {
		t.Fatalf("%d item rows still hold a queue mark after the stop", n)
	}
}

// TestClaimWaitLimitSurvivesAReloadAndARevision: the claim wait is written with the work, rewritten with a new revision and
// recorded by SetServiceLimits like the other limits of the policy, and it is read back after every reopen.
func TestClaimWaitLimitSurvivesAReloadAndARevision(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	st := sampleState()
	st.Work.Limits.ClaimWaitMs = 45_000
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(st, sampleEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	loaded, err := store.Load(ctx, workID)
	if err != nil || loaded.Work.Limits.ClaimWaitMs != 45_000 {
		t.Fatalf("claim wait after a reopen = %d (%v), want 45000", loaded.Work.Limits.ClaimWaitMs, err)
	}

	// A new revision rewrites the row with another value.
	changed := loaded
	changed.Work.ConfigRevision = "rev-next"
	changed.Work.Limits.ClaimWaitMs = 120_000
	changed.NextSeq++
	ev := []work.Event{{Seq: changed.NextSeq - 1, Kind: work.EventWorkReconfigured, CommandRef: "c", Origin: threadcore.OriginHuman}}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(changed, ev, nil)); err != nil {
		t.Fatalf("update: %v", err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	again, err := store.Load(ctx, workID)
	if err != nil || again.Work.Limits.ClaimWaitMs != 120_000 {
		t.Fatalf("claim wait after a revision = %d (%v), want 120000", again.Work.Limits.ClaimWaitMs, err)
	}
}

// TestSetServiceLimitsRecordsTheClaimWait: the limits Core froze with the first registration carry the claim wait to the
// work row, once, as the other limits do.
func TestSetServiceLimitsRecordsTheClaimWait(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	defer closeStore(t, store)
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(sampleState(), sampleEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	l := sampleState().Work.Limits
	l.ClaimWaitMs = 75_000
	if err := store.SetServiceLimits(ctx, workID, l); err != nil {
		t.Fatalf("set limits: %v", err)
	}
	got, err := store.Load(ctx, workID)
	if err != nil || got.Work.Limits.ClaimWaitMs != 75_000 {
		t.Fatalf("claim wait = %d (%v), want 75000", got.Work.Limits.ClaimWaitMs, err)
	}
	// A negative claim wait is refused like any negative limit.
	l.ClaimWaitMs = -1
	if err := store.SetServiceLimits(ctx, workID, l); err == nil {
		t.Fatal("a negative claim wait was recorded")
	}
}

// versionSixteenDatabase builds the database file of the build before this step in dir: the first sixteen migrations applied
// and one work with a ready task, written with the columns of that time.
func versionSixteenDatabase(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "work.db")
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("PRAGMA user_version = 0"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries[:16] {
		body, err := os.ReadFile(filepath.Join("migrations", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(body)); err != nil {
			t.Fatalf("apply %s: %v", e.Name(), err)
		}
	}
	for _, stmt := range []string{
		`INSERT INTO works (id, owner_id, representative_id, config_revision, max_parallel_per_participant, max_attempts, next_seq)
VALUES ('w16', 'owner', 'p1', 'rev', 1, 3, 5)`,
		`INSERT INTO participants (work_id, position, id, agent_id) VALUES ('w16', 0, 'p1', 'agent-1')`,
		`INSERT INTO items (work_id, position, id, author_id, lead_id, assignee_id, addressed_to, parent_id, source_message_id, handover_to,
state, wait_reason, failure_reason, revision, accepted_seq, generation, attempts_used)
VALUES ('w16', 0, 'i1', 'owner', 'p1', 'p1', 'p1', '', '', '', 'ready', '', '', 1, 1, 0, 0)`,
		`INSERT INTO item_goals (work_id, item_id, goal) VALUES ('w16', 'i1', 'an old goal')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	return path
}

// TestMigrationSeventeenOpensADatabaseOfVersionSixteen: the database is copied before the step, the work of version 16 loads
// with an empty queue mark and the claim wait at zero (the default of the domain), and it behaves as before: its ready task
// starts on a schedule, and nothing is handed out.
func TestMigrationSeventeenOpensADatabaseOfVersionSixteen(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	path := versionSixteenDatabase(t, dir)
	store := openStore(t, dir)
	defer closeStore(t, store)

	st, err := store.Load(ctx, "w16")
	if err != nil {
		t.Fatal(err)
	}
	if it := st.Items[0]; it.QueueRole != "" || it.QueuedAtMs != 0 || it.State != work.ItemReady || it.AssigneeID != "p1" {
		t.Fatalf("an item of version 16 loaded as %+v", it)
	}
	if st.Work.Limits.ClaimWaitMs != 0 {
		t.Fatalf("claim wait of version 16 = %d, want 0", st.Work.Limits.ClaimWaitMs)
	}
	if schemaVersionOf(t, path) != newestVersion {
		t.Fatalf("schema version = %d, want %d", schemaVersionOf(t, path), newestVersion)
	}
	if schemaVersionOf(t, path+".v16.bak") != 16 {
		t.Fatalf("the copy is at version %d, want 16", schemaVersionOf(t, path+".v16.bak"))
	}
	next, evs, outs, err := st.Schedule(work.ScheduleInput{
		CommandRef: "sched", Origin: threadcore.OriginSystem, NowMs: 1_000,
		Attempts: []work.AttemptSlot{{AttemptID: "a1", ExecutionRequestID: "ex-1"}},
	})
	if err != nil || len(outs) != 1 || len(evs) == 0 {
		t.Fatalf("schedule of an old work: evs=%v outs=%v err=%v", evs, outs, err)
	}
	for _, e := range evs {
		if e.Kind == work.EventItemAssigned || e.Kind == work.EventItemQueued {
			t.Fatalf("an old work got the event %q", e.Kind)
		}
	}
	if _, _, err := store.Apply(ctx, "w16", "sched", "fp-sched", fixedTransition(next, evs, outs)); err != nil {
		t.Fatalf("apply the schedule of an old work: %v", err)
	}
}
