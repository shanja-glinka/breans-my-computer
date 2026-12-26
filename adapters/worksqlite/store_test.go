package worksqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const workID = "work-1"

// fixedClock is a ports.Clock that always reads the same instant.
type fixedClock struct{ at time.Time }

// Now returns the fixed instant.
func (c fixedClock) Now() time.Time { return c.at }

// testClock returns the clock every test store reads.
func testClock() fixedClock {
	return fixedClock{at: time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)}
}

// dataDir returns a data directory that does not exist yet, so Open creates it with
// mode 0700. The test temporary directory itself is 0755 and would be refused.
func dataDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "data")
}

// openStore opens the store in dir and fails the test on error.
func openStore(t *testing.T, dir string) *worksqlite.Store {
	t.Helper()
	store, err := worksqlite.Open(context.Background(), dir, testClock())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	return store
}

// closeStore closes the store and fails the test on error.
func closeStore(t *testing.T, store *worksqlite.Store) {
	t.Helper()
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
}

// countRows counts the rows that query selects, read through a second connection
// to the database file in dir. The reader waits for a busy file instead of failing at
// once: a cancelled command is rolled back by database/sql in the background and the
// store has one connection, which that rollback closes, and the close of the last
// connection of a WAL database takes the file lock for its checkpoint. A reader that
// opens in that moment (a loaded machine makes it likely) got "database is locked"
// without anything being wrong with the store (IMPL-078 debt of 27.11).
func countRows(t *testing.T, dir, query string) int64 {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, "work.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open raw database: %v", err)
	}
	defer func() { _ = db.Close() }()
	var n int64
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("count rows %q: %v", query, err)
	}
	return n
}

// fixedTransition returns a transition that ignores its input and returns the given result.
func fixedTransition(st work.State, events []work.Event, out []work.Outgoing) workstate.Transition {
	return func(work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return st, events, out, nil
	}
}

// sampleWork returns a work with two participants and explicit limits.
func sampleWork() work.Work {
	return work.Work{
		ID:               workID,
		OwnerID:          "owner",
		RepresentativeID: "p1",
		ConfigRevision:   "rev-7",
		Participants:     []work.Participant{{ID: "p1", AgentID: "agent-1"}, {ID: "p2", AgentID: "agent-2"}},
		Limits:           work.Limits{MaxParallelPerParticipant: 2, MaxAttempts: 3},
	}
}

// sampleState returns a registered state that uses every field of the state types.
func sampleState() work.State {
	return work.State{
		Work: sampleWork(),
		Items: []work.Item{
			{
				ID: "i1", WorkID: workID, AuthorID: "owner", LeadID: "p1", AssigneeID: "p1", AddressedTo: "p1",
				Goal: "first goal", SourceMessageID: "m1", State: work.ItemSubmitted,
				Revision: 4, AcceptedSeq: 1, Generation: 2, Attempts: 2,
			},
			{
				ID: "i2", WorkID: workID, AuthorID: "owner", LeadID: "p2", AssigneeID: "p2", AddressedTo: "p2",
				ParentID: "i1", DependsOn: []string{"i1"}, Goal: "second goal", SourceMessageID: "m2",
				HandoverTo: "p1", State: work.ItemWaiting, WaitReason: work.WaitQuestion,
				Revision: 9, AcceptedSeq: 2, Generation: 1, Attempts: 1,
			},
			{
				ID: "i3", WorkID: workID, AuthorID: "owner", LeadID: "p1", AssigneeID: "p1", AddressedTo: "p1",
				DependsOn: []string{"i1", "i2"}, Goal: "third goal", State: work.ItemFailed,
				FailureReason: "executor refused", Revision: 2, AcceptedSeq: 3,
			},
		},
		Attempts: []work.Attempt{
			{ID: "a1", ItemID: "i1", Generation: 1, ExecutionRequestID: "ex-1", ParticipantID: "p1", Outcome: work.OutcomeSuperseded},
			{
				ID: "a2", ItemID: "i1", Generation: 2, ExecutionRequestID: "ex-2", ParticipantID: "p1",
				Outcome: work.OutcomeSubmitted,
				Result: &work.Result{
					ItemID: "i1", AttemptID: "a2", SubmittedBy: "p1", Text: "the answer",
					Evidence: []string{"log line 1", "log line 2"},
				},
			},
			{ID: "a3", ItemID: "i2", Generation: 1, ExecutionRequestID: "ex-3", ParticipantID: "p2", Outcome: work.OutcomeSuspended},
		},
		Questions: []work.Question{
			{ID: "q1", ItemID: "i2", AskedBy: "p2", Text: "which branch?"},
			{ID: "q2", ItemID: "i1", AskedBy: "p1", Text: "is it final?", AnswerMessageID: "m9"},
		},
		Messages: []work.Message{
			{ID: "m1", AuthorID: "owner", Text: "please do the first thing", AddressedTo: "p1", ItemID: "i1", Seq: 10},
			{ID: "m2", AuthorID: "owner", Text: "and the second thing", AddressedTo: "p2", ReplyToQuestionID: "q1", ItemID: "i2", Seq: 11, NeedsClarification: true},
			{ID: "m9", AuthorID: "p1", Text: "the final answer", AddressedTo: "p1", ReplyToQuestionID: "q2", Seq: 12},
		},
		NextSeq: 12,
	}
}

// sampleEvents returns the journal events that lead from sequence 10 to sampleState.
func sampleEvents() []work.Event {
	return []work.Event{
		{Seq: 10, Kind: work.EventWorkRegistered, CommandRef: "cmd-1", Origin: threadcore.OriginSystem},
		{Seq: 11, Kind: work.EventItemAccepted, ItemID: "i1", CommandRef: "cmd-1", Origin: threadcore.OriginHuman},
	}
}

// sampleOutgoing returns two outgoing requests in the order they were written.
func sampleOutgoing() []work.Outgoing {
	return []work.Outgoing{
		{Kind: work.OutgoingExecute, WorkID: workID, ExecutionRequestID: "ex-2", ItemID: "i1", Generation: 2, ParticipantID: "p1"},
		{Kind: work.OutgoingCancel, WorkID: workID, ExecutionRequestID: "ex-3", ItemID: "i2", Generation: 1, ParticipantID: "p2"},
	}
}

// registerSample registers sampleState with the journal and outbox of the sample.
func registerSample(t *testing.T, store *worksqlite.Store) {
	t.Helper()
	if _, _, err := store.Apply(context.Background(), workID, "cmd-1", "fp-1",
		fixedTransition(sampleState(), sampleEvents(), sampleOutgoing())); err != nil {
		t.Fatalf("register sample: %v", err)
	}
}

func TestRoundTripKeepsEveryField(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := sampleState()
	want.Items[2].Replaces = want.Items[1].ID
	want.Items[2].Return = &work.PartReturn{By: "alice", Reason: "Мелкий текст <b>", Criterion: 2, OwnerQuote: &work.OwnerQuote{MessageID: "m1", Text: "крупно"}, Seq: 9, Attempt: "a-1"}
	want.Attempts[1].Snapshot.ProjectRead = true
	rec, got, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, sampleEvents(), sampleOutgoing()))
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !rec.Applied || rec.Replayed || rec.FirstSeq != 10 || rec.LastSeq != 11 {
		t.Fatalf("receipt = %+v", rec)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("apply returned %+v, want %+v", got, want)
	}
	if err := store.SetEngineer(ctx, workID); err != nil {
		t.Fatalf("record the engineering contract: %v", err)
	}
	want.Work.Engineer = true
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !reflect.DeepEqual(loaded, want) {
		t.Fatalf("load returned %+v, want %+v", loaded, want)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM events WHERE work_id = 'work-1'"); n != 2 {
		t.Fatalf("journal rows = %d, want 2", n)
	}
	closeStore(t, store)

	reopened := openStore(t, dir)
	reloaded, err := reopened.Load(ctx, workID)
	if err != nil {
		t.Fatalf("load after reopen: %v", err)
	}
	if !reflect.DeepEqual(reloaded, want) {
		t.Fatalf("reload after reopen returned %+v, want %+v", reloaded, want)
	}
	closeStore(t, reopened)
}

func TestConcurrentAssignmentsApplyOnce(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	seed := work.State{
		Work: sampleWork(),
		Items: []work.Item{{
			ID: "i1", WorkID: workID, AuthorID: "owner", LeadID: "p1", AssigneeID: "p1", AddressedTo: "p1",
			Goal: "goal", State: work.ItemReady, Revision: 1, AcceptedSeq: 1,
		}},
		NextSeq: 2,
	}
	seedEvents := []work.Event{{Seq: 1, Kind: work.EventWorkRegistered, CommandRef: "seed", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, workID, "seed", "fp-seed", fixedTransition(seed, seedEvents, nil)); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Both assignments read revision 1 and try to bump it; only the first one may commit.
	const observed = int64(1)
	assign := func(ref string) workstate.Transition {
		return func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			it, ok := s.Item("i1")
			if !ok {
				return s, nil, nil, errors.New("item i1 is missing")
			}
			if it.Revision != observed {
				return s, nil, nil, work.StaleRevisionError{Current: it}
			}
			next := s
			next.Items = slices.Clone(s.Items)
			next.Items[0].Revision++
			next.Items[0].AssigneeID = ref
			next.NextSeq++
			ev := work.Event{Seq: s.NextSeq, Kind: work.EventItemAssigned, ItemID: "i1", CommandRef: ref, Origin: threadcore.OriginSystem}
			return next, []work.Event{ev}, nil, nil
		}
	}

	type outcome struct {
		rec workstate.Receipt
		err error
	}
	refs := []string{"cmd-a", "cmd-b"}
	outcomes := make([]outcome, len(refs))
	var wg sync.WaitGroup
	for i, ref := range refs {
		wg.Go(func() {
			rec, _, err := store.Apply(ctx, workID, ref, "fp-"+ref, assign(ref))
			outcomes[i] = outcome{rec: rec, err: err}
		})
	}
	wg.Wait()

	applied, refused := 0, 0
	for _, o := range outcomes {
		switch {
		case o.err == nil && o.rec.Applied:
			applied++
		case errors.Is(o.err, work.ErrStaleRevision) && !o.rec.Applied && o.rec.Refusal == "stale_revision":
			refused++
		default:
			t.Fatalf("unexpected outcome: receipt %+v, err %v", o.rec, o.err)
		}
	}
	if applied != 1 || refused != 1 {
		t.Fatalf("applied = %d, refused = %d; want one of each", applied, refused)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded.Items[0].Revision != 2 || loaded.NextSeq != 3 {
		t.Fatalf("revision = %d, next seq = %d; want 2 and 3", loaded.Items[0].Revision, loaded.NextSeq)
	}
	closeStore(t, store)
}

func TestApplyHoldsWriteLockBeforeTransition(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	other, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, "work.db")+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatalf("open second connection: %v", err)
	}
	defer func() { _ = other.Close() }()
	conn, err := other.Conn(ctx)
	if err != nil {
		t.Fatalf("take second connection: %v", err)
	}
	defer func() { _ = conn.Close() }()

	secondWriter := false
	probe := func(work.State) (work.State, []work.Event, []work.Outgoing, error) {
		if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err == nil {
			secondWriter = true
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
		return sampleState(), sampleEvents(), nil, nil
	}
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", probe); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if secondWriter {
		t.Fatal("a second writer began while the transition ran; the write transaction is not BEGIN IMMEDIATE")
	}
	closeStore(t, store)
}

func TestReplayAfterReopenReturnsStoredReceipt(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	first, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1",
		fixedTransition(sampleState(), sampleEvents(), sampleOutgoing()))
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	called := false
	again := func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		called = true
		return s, nil, nil, nil
	}
	replay, state, err := store.Apply(ctx, workID, "cmd-1", "fp-1", again)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if called {
		t.Fatal("the transition of a replayed command ran again")
	}
	if !replay.Replayed || !replay.Applied || replay.FirstSeq != first.FirstSeq || replay.LastSeq != first.LastSeq {
		t.Fatalf("replay receipt = %+v, first receipt = %+v", replay, first)
	}
	if !replay.At.Equal(first.At) {
		t.Fatalf("replay time = %v, want %v", replay.At, first.At)
	}
	if !reflect.DeepEqual(state, sampleState()) {
		t.Fatalf("replay returned state %+v, want the current state", state)
	}
	closeStore(t, store)
}

func TestFingerprintMismatchIsRefused(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	registerSample(t, store)
	called := false
	_, _, err := store.Apply(ctx, workID, "cmd-1", "fp-other", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		called = true
		return s, nil, nil, nil
	})
	if !errors.Is(err, workstate.ErrFingerprintMismatch) {
		t.Fatalf("err = %v, want ErrFingerprintMismatch", err)
	}
	if called {
		t.Fatal("the transition ran for a reused command id")
	}
	closeStore(t, store)
}

func TestRefusalIsStoredAndReplayedAfterReopen(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	refuse := func(work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return work.State{}, nil, nil, fmt.Errorf("%w: bad field", work.ErrInvalid)
	}
	rec, state, err := store.Apply(ctx, workID, "cmd-bad", "fp-bad", refuse)
	if !errors.Is(err, work.ErrInvalid) || rec.Applied || rec.Refusal != "invalid" || rec.Replayed {
		t.Fatalf("refusal: receipt %+v, err %v", rec, err)
	}
	if !reflect.DeepEqual(state, sampleState()) {
		t.Fatalf("refusal returned state %+v, want the current state", state)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	called := false
	rec, state, err = store.Apply(ctx, workID, "cmd-bad", "fp-bad", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		called = true
		return s, nil, nil, nil
	})
	if called {
		t.Fatal("the transition of a refused command ran again")
	}
	if !errors.Is(err, work.ErrInvalid) || rec.Applied || rec.Refusal != "invalid" || !rec.Replayed {
		t.Fatalf("replayed refusal: receipt %+v, err %v", rec, err)
	}
	if !reflect.DeepEqual(state, sampleState()) {
		t.Fatalf("replayed refusal returned state %+v, want the current state", state)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM events"); n != 2 {
		t.Fatalf("journal rows = %d, want 2 (a refusal writes no event)", n)
	}
	closeStore(t, store)
}

// TestOwnerRefusalKeepsItsCodeAfterReopen: the refusal not_held of the owner's resume (OQ-34) is stored under its own code,
// so the command delivered again after a restart answers the same code and still matches its sentinel.
func TestOwnerRefusalKeepsItsCodeAfterReopen(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	refuse := func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.ResumeWork(work.ResumeWorkInput{CommandRef: "cmd-resume", Origin: threadcore.OriginHuman, ActorID: s.Work.OwnerID})
	}
	rec, _, err := store.Apply(ctx, workID, "cmd-resume", "fp-resume", refuse)
	if !errors.Is(err, work.ErrInvalidTransition) || work.RefusalCode(err) != work.CodeNotHeld || rec.Applied || rec.Refusal != work.CodeNotHeld {
		t.Fatalf("refusal: receipt %+v, err %v", rec, err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	rec, _, err = store.Apply(ctx, workID, "cmd-resume", "fp-resume", refuse)
	if !errors.Is(err, work.ErrInvalidTransition) || work.RefusalCode(err) != work.CodeNotHeld || rec.Refusal != work.CodeNotHeld || !rec.Replayed {
		t.Fatalf("replayed refusal: receipt %+v, err %v", rec, err)
	}
	closeStore(t, store)
}

func TestRefusalOnUnregisteredWorkIsNotStored(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	const otherWork = "work-2"
	notYet := func(work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return work.State{}, nil, nil, fmt.Errorf("%w: not registered yet", work.ErrNotFound)
	}
	rec, state, err := store.Apply(ctx, otherWork, "cmd-1", "fp-1", notYet)
	if !errors.Is(err, work.ErrNotFound) || rec.Applied || state.Work.ID != "" {
		t.Fatalf("unregistered refusal: receipt %+v, state %+v, err %v", rec, state, err)
	}

	register := work.State{
		Work: work.Work{
			ID: otherWork, OwnerID: "owner", RepresentativeID: "p1", ConfigRevision: "rev-1",
			Participants: []work.Participant{{ID: "p1", AgentID: "agent-1"}},
			Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1},
		},
		NextSeq: 2,
	}
	registerEvents := []work.Event{{Seq: 1, Kind: work.EventWorkRegistered, CommandRef: "reg-2", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, otherWork, "reg-2", "fp-reg", fixedTransition(register, registerEvents, nil)); err != nil {
		t.Fatalf("register: %v", err)
	}

	// The refused command was not stored, so the retry after the registration runs.
	retried, _, err := store.Apply(ctx, otherWork, "cmd-1", "fp-1", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s, nil, nil, nil
	})
	if err != nil || !retried.Applied || retried.Replayed {
		t.Fatalf("retry: receipt %+v, err %v; want a fresh applied receipt", retried, err)
	}
	closeStore(t, store)
}

func TestInfrastructureErrorWritesNothing(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	boom := errors.New("disk on fire")
	failing := func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		next := s
		next.Items = slices.Clone(s.Items)
		next.Items[0].Goal = "changed"
		next.NextSeq = s.NextSeq + 1
		ev := work.Event{Seq: s.NextSeq, Kind: work.EventItemAccepted, ItemID: "i1", CommandRef: "cmd-x", Origin: threadcore.OriginHuman}
		out := []work.Outgoing{{Kind: work.OutgoingCancel, ExecutionRequestID: "ex-x", ItemID: "i1", Generation: 1, ParticipantID: "p1"}}
		return next, []work.Event{ev}, out, boom
	}
	rec, state, err := store.Apply(ctx, workID, "cmd-x", "fp-x", failing)
	if !errors.Is(err, boom) || rec.Applied || rec.Replayed || rec.Refusal != "" || !reflect.DeepEqual(state, work.State{}) {
		t.Fatalf("infrastructure error: receipt %+v, state %+v, err %v", rec, state, err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil || !reflect.DeepEqual(loaded, sampleState()) {
		t.Fatalf("state after infrastructure error = %+v, err %v; want the sample", loaded, err)
	}
	pending, err := store.Pending(ctx, 10)
	if err != nil || len(pending) != len(sampleOutgoing()) {
		t.Fatalf("pending after infrastructure error = %d, err %v; want %d", len(pending), err, len(sampleOutgoing()))
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM events"); n != 2 {
		t.Fatalf("journal rows = %d, want 2", n)
	}

	// The same command with a working transition is not a replay.
	retried, _, err := store.Apply(ctx, workID, "cmd-x", "fp-x", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s, nil, nil, nil
	})
	if err != nil || !retried.Applied || retried.Replayed {
		t.Fatalf("retry after infrastructure error: receipt %+v, err %v", retried, err)
	}
	closeStore(t, store)
}

func TestCancelledContextWritesNothing(t *testing.T) {
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, _, err := store.Apply(ctx, workID, "cmd-c", "fp-c", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		cancel()
		next := s
		next.NextSeq = s.NextSeq + 1
		return next, []work.Event{{Seq: s.NextSeq, Kind: work.EventItemAccepted, CommandRef: "cmd-c", Origin: threadcore.OriginHuman}}, nil, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if n := countRows(t, dir, "SELECT COUNT(*) FROM events"); n != 2 {
		t.Fatalf("journal rows = %d after a cancelled command, want 2", n)
	}
	closeStore(t, store)
}

func TestOutboxIsOrderedAndAckIsIdempotent(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	registerSample(t, store)
	out := sampleOutgoing()

	pending, err := store.Pending(ctx, 10)
	if err != nil {
		t.Fatalf("pending: %v", err)
	}
	if len(pending) != 2 || pending[0].Outgoing != out[0] || pending[1].Outgoing != out[1] || pending[0].WorkID != workID {
		t.Fatalf("pending = %+v, want the two requests in order", pending)
	}
	if pending[0].ID >= pending[1].ID {
		t.Fatalf("pending ids %d, %d are not ascending", pending[0].ID, pending[1].ID)
	}
	if err := store.Ack(ctx, pending[0].ID); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if err := store.Ack(ctx, pending[0].ID); err != nil {
		t.Fatalf("second ack: %v", err)
	}
	left, err := store.Pending(ctx, 10)
	if err != nil || len(left) != 1 || left[0].Outgoing != out[1] {
		t.Fatalf("pending after ack = %+v, err %v; want only the second request", left, err)
	}
	if err := store.Ack(ctx, pending[1].ID); err != nil {
		t.Fatalf("ack second request: %v", err)
	}
	if left, err := store.Pending(ctx, 10); err != nil || len(left) != 0 {
		t.Fatalf("pending after all acks = %+v, err %v; want none", left, err)
	}
	if err := store.Ack(ctx, 999999); err == nil {
		t.Fatal("ack of an id the outbox never wrote succeeded")
	}
	if _, err := store.Pending(ctx, 0); err == nil {
		t.Fatal("pending with a zero limit succeeded")
	}
	closeStore(t, store)
}

func TestLoadUnknownWork(t *testing.T) {
	store := openStore(t, dataDir(t))
	if _, err := store.Load(context.Background(), "missing"); !errors.Is(err, workstate.ErrUnknownWork) {
		t.Fatalf("load of an unregistered work: err = %v, want ErrUnknownWork", err)
	}
	closeStore(t, store)
}

func TestSecondOpenIsLockedUntilClose(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	first := openStore(t, dir)
	if _, err := worksqlite.Open(ctx, dir, testClock()); !errors.Is(err, workstate.ErrLocked) {
		t.Fatalf("second open: err = %v, want ErrLocked", err)
	}
	closeStore(t, first)
	second, err := worksqlite.Open(ctx, dir, testClock())
	if err != nil {
		t.Fatalf("open after close: %v", err)
	}
	closeStore(t, second)
}

func TestOpenCreatesPrivateDirectoryAndDatabase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "work")
	store := openStore(t, dir)
	closeStore(t, store)
	for path, want := range map[string]os.FileMode{
		dir:                                 0o700,
		filepath.Join(dir, "work.db"):       0o600,
		filepath.Join(dir, "workcore.lock"): 0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Fatalf("%s mode = %o, want %o", path, got, want)
		}
	}
}

func TestOpenRefusesGroupReadableDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if _, err := worksqlite.Open(context.Background(), dir, testClock()); !errors.Is(err, worksqlite.ErrInsecureDir) {
		t.Fatalf("open of a 0755 directory: err = %v, want ErrInsecureDir", err)
	}
}

func TestWorksListsRegisteredWorks(t *testing.T) {
	store := openStore(t, dataDir(t))
	ids, err := store.Works(context.Background())
	if err != nil || len(ids) != 0 {
		t.Fatalf("works of an empty store = %v, %v; want none", ids, err)
	}
	registerSample(t, store)
	ids, err = store.Works(context.Background())
	if err != nil || len(ids) != 1 || ids[0] != workID {
		t.Fatalf("works after registration = %v, %v; want [%s]", ids, err, workID)
	}
	closeStore(t, store)
}
