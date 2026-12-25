package worksqlite_test

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// movingClock is a clock a test moves forward.
type movingClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *movingClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *movingClock) add(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

// withClock reopens the store of the fixture on clk.
func (f *assistantFixture) withClock(t *testing.T, clk *movingClock) {
	t.Helper()
	closeStore(t, f.store)
	store, err := worksqlite.Open(t.Context(), f.dir, clk)
	if err != nil {
		t.Fatal(err)
	}
	f.store = store
}

// acceptClaimed applies an owner message through an intake that claims its item for the local lane.
func (f *assistantFixture) acceptClaimed(t *testing.T, seq int64) (workbridgev1.WorkInput, workstate.LocalClaim) {
	t.Helper()
	input, command := assistantMessage(f.grant, seq)
	ack, answer, err := workruntime.NewAssistantIntake(f.store, testClock()).WithLocalClaims().Apply(t.Context(), input, command)
	if err != nil || !ack.Matches(input) || answer.Outcome != workstate.AckAccepted {
		t.Fatalf("accept %d: %+v %+v %v", seq, ack, answer, err)
	}
	return input, workstate.LocalClaim{Scope: f.grant.Scope, ItemID: input.ItemID, InputID: input.Origin.InputID, WorkSeq: seq}
}

func itemState(t *testing.T, st work.State, id string) work.ItemState {
	t.Helper()
	it, ok := st.Item(id)
	if !ok {
		t.Fatalf("no item %q", id)
	}
	return it.State
}

// The schedule passes over an item the local lane claimed in the intake of its owner message, even with Bridge keys to start it
// on, and the Start of the lane takes it (IMPL-083 phase 4 L4W).
func TestClaimedOwnerMessageWaitsForTheLocalRoute(t *testing.T) {
	f := openAssistantFixture(t)
	input, claim := f.acceptClaimed(t, 1)
	core := &coreGrants{grant: bridgeGrant(1, 8), found: true}
	st := scheduleOnce(t, f, core)
	if len(st.Attempts) != 0 || itemState(t, st, input.ItemID) != work.ItemReady {
		t.Fatalf("the schedule started a claimed item: %+v", st.Attempts)
	}
	f.reserve(t, input)
	st, err := f.store.Load(t.Context(), workID)
	if err != nil || len(st.Attempts) != 1 || itemState(t, st, input.ItemID) != work.ItemRunning {
		t.Fatalf("the local Start of the claimed item: %+v %v", st.Attempts, err)
	}
	// A routed claim is not released or retried any more.
	if err := f.store.ReleaseLocalClaim(t.Context(), claim); err != nil {
		t.Fatal(err)
	}
	if due, err := f.store.DueLocalClaims(t.Context(), 16); err != nil || len(due) != 0 {
		t.Fatalf("due after the Start: %+v %v", due, err)
	}
}

// A released claim gives its item back to the schedule; an intake without claims holds nothing.
func TestReleasedClaimGoesBackToTheSchedule(t *testing.T) {
	f := openAssistantFixture(t)
	input, claim := f.acceptClaimed(t, 1)
	if err := f.store.ReleaseLocalClaim(t.Context(), claim); err != nil {
		t.Fatal(err)
	}
	core := &coreGrants{grant: bridgeGrant(1, 8), found: true}
	if st := scheduleOnce(t, f, core); len(st.Attempts) != 1 || st.Attempts[0].ItemID != input.ItemID {
		t.Fatalf("a released item is not scheduled: %+v", st.Attempts)
	}
	plain := f.accept(t, 2)
	if st := scheduleOnce(t, f, core); len(st.Attempts) != 2 || st.Attempts[1].ItemID != plain.ItemID {
		t.Fatalf("an unclaimed item is not scheduled: %+v", st.Attempts)
	}
}

// A message with files is not claimed by the local lane: the schedule starts it on its Bridge keys at once, as the Bridge turn stages the
// files (IMPL-071 P7) and the local turn does not yet.
func TestOwnerMessageWithFilesStaysWithTheSchedule(t *testing.T) {
	f := openAssistantFixture(t)
	input, command := assistantMessage(f.grant, 1)
	args, err := json.Marshal(workbridgev1.AcceptMessageArgs{Text: "look at this", Files: []workbridgev1.MessageFile{{
		ID: "11111111-1111-4111-8111-111111111111", Name: "report.pdf", ContentType: "application/pdf", Bytes: 10, SHA256: strings.Repeat("a", 64),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	command.Args = args
	rebindAssistantCommand(t, &input, command)
	ack, answer, err := workruntime.NewAssistantIntake(f.store, testClock()).WithLocalClaims().Apply(t.Context(), input, command)
	if err != nil || !ack.Matches(input) || answer.Outcome != workstate.AckAccepted {
		t.Fatalf("accept: %+v %+v %v", ack, answer, err)
	}
	if due, err := f.store.DueLocalClaims(t.Context(), 16); err != nil || len(due) != 0 {
		t.Fatalf("a message with files was claimed: %+v %v", due, err)
	}
	core := &coreGrants{grant: bridgeGrant(1, 8), found: true}
	if st := scheduleOnce(t, f, core); len(st.Attempts) != 1 || st.Attempts[0].ItemID != input.ItemID {
		t.Fatalf("the message with files is not scheduled: %+v", st.Attempts)
	}
}

// A plain owner message asking for an image needs the same file-bearing turn as an upload.
func TestOwnerImageRequestStaysWithTheFileBearingSchedule(t *testing.T) {
	f := openAssistantFixture(t)
	input, command := assistantMessage(f.grant, 1)
	args, err := json.Marshal(workbridgev1.AcceptMessageArgs{Text: "Можешь нарисовать кота?"})
	if err != nil {
		t.Fatal(err)
	}
	command.Args = args
	rebindAssistantCommand(t, &input, command)
	ack, answer, err := workruntime.NewAssistantIntake(f.store, testClock()).WithLocalClaims().Apply(t.Context(), input, command)
	if err != nil || !ack.Matches(input) || answer.Outcome != workstate.AckAccepted {
		t.Fatalf("image request rejected: %v", err)
	}
	if due, e := f.store.DueLocalClaims(t.Context(), 16); e != nil || len(due) != 0 {
		t.Fatal("image request reserved for text lane", e)
	}
	core := &coreGrants{grant: bridgeGrant(1, 8), found: true}
	if st := scheduleOnce(t, f, core); len(st.Attempts) != 1 || st.Attempts[0].ItemID != input.ItemID {
		t.Fatal("the image request did not reach Bridge")
	}
}

// A claim the route could not take is due after its grace, retried with a growing pause, and released after its last try; a claim
// nobody routes stops holding its item when its hold ends.
func TestClaimRetriesThenGoesBackToTheSchedule(t *testing.T) {
	f := openAssistantFixture(t)
	clk := &movingClock{at: testClock().Now()}
	f.withClock(t, clk)
	input, claim := f.acceptClaimed(t, 1)
	if due, err := f.store.DueLocalClaims(t.Context(), 16); err != nil || len(due) != 0 {
		t.Fatalf("due within the grace: %+v %v", due, err)
	}
	clk.add(31 * time.Second)
	due, err := f.store.DueLocalClaims(t.Context(), 16)
	if err != nil || len(due) != 1 || due[0].ItemID != input.ItemID || due[0].InputID != claim.InputID || due[0].WorkSeq != 1 ||
		due[0].Text != "question 1" || due[0].Scope != f.grant.Scope {
		t.Fatalf("due after the grace: %+v %v", due, err)
	}
	core := &coreGrants{grant: bridgeGrant(1, 8), found: true}
	for try, pause := range []time.Duration{6 * time.Second, 11 * time.Second} {
		if err := f.store.DeferLocalClaim(t.Context(), due[0], 3); err != nil {
			t.Fatal(err)
		}
		if again, err := f.store.DueLocalClaims(t.Context(), 16); err != nil || len(again) != 0 {
			t.Fatalf("due right after try %d: %+v %v", try, again, err)
		}
		if st := scheduleOnce(t, f, core); len(st.Attempts) != 0 {
			t.Fatalf("a deferred claim lost its item after try %d: %+v", try, st.Attempts)
		}
		clk.add(pause)
		if again, err := f.store.DueLocalClaims(t.Context(), 16); err != nil || len(again) != 1 {
			t.Fatalf("due after the pause of try %d: %+v %v", try, again, err)
		}
	}
	if err := f.store.DeferLocalClaim(t.Context(), due[0], 3); err != nil {
		t.Fatal(err)
	}
	if again, err := f.store.DueLocalClaims(t.Context(), 16); err != nil || len(again) != 0 {
		t.Fatalf("due after the last try: %+v %v", again, err)
	}
	if st := scheduleOnce(t, f, core); len(st.Attempts) != 1 || st.Attempts[0].ItemID != input.ItemID {
		t.Fatalf("a claim released after its tries keeps its item: %+v", st.Attempts)
	}

	second, _ := f.acceptClaimed(t, 2)
	if st := scheduleOnce(t, f, core); len(st.Attempts) != 1 {
		t.Fatalf("a fresh claim lost its item: %+v", st.Attempts)
	}
	clk.add(11 * time.Minute)
	if st := scheduleOnce(t, f, core); len(st.Attempts) != 2 || st.Attempts[1].ItemID != second.ItemID {
		t.Fatalf("an expired claim still holds its item: %+v", st.Attempts)
	}
}
