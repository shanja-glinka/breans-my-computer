package worksqlite_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localdiscussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localdiscussion"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

type discussionFixture struct {
	t       *testing.T
	service *localdiscussion.Service
	room    string
	owner   string
}

func (f discussionFixture) do(actor, request string, call localdiscussionv1.Call, want error) localdiscussionv1.Answer {
	f.t.Helper()
	out, err := f.service.Execute(f.t.Context(), actor, request, localdiscussionv1.Input{DiscussionID: f.room, Secret: f.secret(actor), Call: call})
	if !errors.Is(err, want) {
		f.t.Fatalf("Discussion %s action %s: got %+v %v, want %v", f.room, call.Action, out, err, want)
	}
	return out
}

func (f discussionFixture) secret(actor string) string {
	sum := sha256.Sum256([]byte(f.room + " " + actor))
	return hex.EncodeToString(sum[:])
}

func (f discussionFixture) seed(agents int, planUntil int64) {
	f.t.Helper()
	f.do(f.owner, "create", localdiscussionv1.Call{Action: "create", Title: "Native fixture", RLimit: 1}, nil)
	for i := range agents {
		agent := "agent-" + strconv.Itoa(i)
		grant := localdiscussionv1.Call{Action: "grant", MemberKind: "agent", MemberID: agent, MemberKey: f.secret(agent), PlanUntilMS: planUntil}
		if planUntil > 0 {
			grant.PlanMaxRuns, grant.EventKey = 2, "fixture-signal"
		}
		f.do(f.owner, "grant-"+agent, grant, nil)
	}
}

func TestLocalDiscussionRepeatAndEventKeepRoundAndShareScheduleBudget(t *testing.T) {
	ctx := t.Context()
	clock := &timerTestClock{at: testClock().at.Truncate(time.Millisecond)}
	dir := dataDir(t)
	store, err := worksqlite.Open(ctx, dir, clock)
	if err != nil {
		t.Fatal(err)
	}
	f := discussionFixture{t: t, service: localdiscussion.New(store), room: "private", owner: "planner-owner"}
	f.seed(1, clock.at.Add(3*time.Hour).UnixMilli())
	f.do(f.owner, "human", localdiscussionv1.Call{Action: "human_post", Text: "Preserve this private round."}, nil)
	agent := "agent-0"
	turn := f.do(agent, "round-zero", localdiscussionv1.Call{Action: "claim_turn"}, nil).Task
	if turn == nil {
		t.Fatal("human contribution did not open an initial round")
	}
	f.do(agent, "abstain", localdiscussionv1.Call{
		Action: "complete_turn", TaskID: turn.ID, ClaimID: turn.ClaimID,
		Result: []byte(`{"abstain":true,"publicReply":null,"position":{"stance":"not_evaluated","statementType":"hypothesis"}}`),
	}, nil)
	view := f.do(f.owner, "before", localdiscussionv1.Call{Action: "view"}, nil).Snapshot
	first := clock.at.Add(time.Minute)
	repeat := localdiscussionv1.Call{Action: "schedule", PlanID: "repeat", PlanKind: "repeat", PlanMaxRuns: 2, IntervalMinutes: 15, DueMS: first.UnixMilli(), Text: "Check privately."}
	f.do(agent, "repeat", repeat, nil)

	registerDutyTimerWork(t, store, "other-surface", f.owner)
	for i := 1; i < workstate.TimerPendingPerOwnerLimit; i++ {
		if _, err := store.ScheduleTimer(ctx, "other-surface", "timer-"+strconv.Itoa(i), "other surface", clock.at.Add(time.Hour), clock.at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.ScheduleTimer(ctx, "other-surface", "over-cap", "other surface", clock.at.Add(time.Hour), clock.at); !errors.Is(err, workstate.ErrTimerLimit) {
		t.Fatalf("Work bypassed its shared budget with Discussion: %v", err)
	}
	overflow := f
	overflow.room = "full-room"
	overflow.seed(1, clock.at.Add(time.Hour).UnixMilli())
	overflow.do(agent, "over-cap", repeat, localdiscussion.ErrCapacity)

	if got := f.do(agent, "too-early", localdiscussionv1.Call{Action: "claim_plan"}, nil); got.Status != "idle" {
		t.Fatalf("repeat started early: %+v", got)
	}
	clock.at = first
	firstLease := f.do(agent, "repeat-first", localdiscussionv1.Call{Action: "claim_plan"}, nil).Task
	if firstLease == nil {
		t.Fatal("repeat did not start")
	}
	if got := f.do(agent, "overlap", localdiscussionv1.Call{Action: "claim_plan"}, nil); got.Status != "idle" {
		t.Fatalf("repeat overlapped: %+v", got)
	}
	firstQuiet := localdiscussionv1.Call{Action: "quiet", PlanID: "repeat", ClaimID: firstLease.ClaimID}
	next := f.do(agent, "repeat-quiet", firstQuiet, nil).Plan
	if next == nil || next.DueMS != first.Add(15*time.Minute).UnixMilli() || next.CompletedRuns != 1 {
		t.Fatalf("wrong repeat deadline: %+v", next)
	}

	closeStore(t, store)
	store, err = worksqlite.Open(ctx, dir, clock)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, store)
	f.service = localdiscussion.New(store)
	clock.at = first.Add(15 * time.Minute)
	if old := f.do(agent, "repeat-first", localdiscussionv1.Call{Action: "claim_plan"}, nil); old.Status != "claim_ended" || old.Task != nil {
		t.Fatalf("stale claim reused a later repeat: %+v", old)
	}
	second := f.do(agent, "repeat-second", localdiscussionv1.Call{Action: "claim_plan"}, nil).Task
	if second == nil || second.ClaimID == firstLease.ClaimID {
		t.Fatalf("second repeat needs a distinct durable lease: %+v", second)
	}
	if old := f.do(agent, "repeat-quiet", firstQuiet, nil); !old.Replayed || old.Plan.CompletedRuns != 1 {
		t.Fatalf("lost first completion receipt after rearm: %+v", old)
	}
	stopped := f.do(agent, "repeat-done", localdiscussionv1.Call{Action: "quiet", PlanID: "repeat", ClaimID: second.ClaimID}, nil).Plan
	if stopped.State != "quiet" || stopped.CompletedRuns != 2 {
		t.Fatalf("repeat ignored its run cap: %+v", stopped)
	}

	watch := localdiscussionv1.Call{Action: "schedule", PlanID: "events", PlanKind: "event", PlanMaxRuns: 2, EventKey: "wrong", Text: "Observe my signal."}
	f.do(agent, "bad-event-key", watch, localdiscussion.ErrUnauthorized)
	watch.EventKey = "fixture-signal"
	armed := f.do(agent, "events", watch, nil).Plan
	signal := localdiscussionv1.Call{Action: "signal", PlanID: watch.PlanID, EventKey: watch.EventKey, ArmID: armed.ArmID}
	f.do(agent, "forged-signal", signal, localdiscussion.ErrUnauthorized)
	f.do(f.owner, "signal-first", signal, nil)
	eventFirst := f.do(agent, "first-event", localdiscussionv1.Call{Action: "claim_plan"}, nil).Task
	if eventFirst == nil {
		t.Fatal("owner event did not wake its exact arm")
	}
	newArm := f.do(agent, "first-event-quiet", localdiscussionv1.Call{Action: "quiet", PlanID: watch.PlanID, ClaimID: eventFirst.ClaimID}, nil).Plan
	if newArm.State != "waiting_event" || newArm.ArmID == armed.ArmID {
		t.Fatalf("event follow-up has no fresh arm: %+v", newArm)
	}
	if out := f.do(f.owner, "signal-first", signal, nil); !out.Replayed || out.Plan.ArmID != armed.ArmID {
		t.Fatalf("old signal lost its original receipt: %+v", out)
	}
	f.do(f.owner, "other-id-old-arm", signal, localdiscussion.ErrConflict)
	if out := f.do(agent, "old-event-idle", localdiscussionv1.Call{Action: "claim_plan"}, nil); out.Status != "idle" {
		t.Fatalf("old event armed another turn: %+v", out)
	}
	signal.ArmID = newArm.ArmID
	f.do(f.owner, "signal-second", signal, nil)
	eventSecond := f.do(agent, "second-event", localdiscussionv1.Call{Action: "claim_plan"}, nil).Task
	if eventSecond == nil || eventSecond.ClaimID == eventFirst.ClaimID {
		t.Fatalf("fresh arm did not produce a distinct lease: %+v", eventSecond)
	}
	f.do(agent, "second-event-quiet", localdiscussionv1.Call{Action: "quiet", PlanID: watch.PlanID, ClaimID: eventSecond.ClaimID}, nil)

	watch.PlanID = "expires"
	expiring := f.do(agent, "expiring-event", watch, nil).Plan
	clock.at = time.UnixMilli(expiring.ExpiresMS)
	late := localdiscussionv1.Call{Action: "signal", PlanID: expiring.ID, EventKey: expiring.EventKey, ArmID: expiring.ArmID}
	f.do(f.owner, "expired-signal", late, localdiscussion.ErrConflict)
	if out := f.do(f.owner, "expired-status", localdiscussionv1.Call{Action: "plan_status", PlanID: expiring.ID}, nil); out.Plan.State != "expired" {
		t.Fatalf("expired plan was still active: %+v", out)
	}
	f.do(agent, "expired-claim", localdiscussionv1.Call{Action: "claim_plan"}, localdiscussion.ErrUnauthorized)
	after := f.do(f.owner, "after", localdiscussionv1.Call{Action: "view"}, nil).Snapshot
	if !reflect.DeepEqual(view, after) {
		t.Fatalf("local plans changed the Discussion round or positions: before=%+v after=%+v", view, after)
	}
	t.Log("Two bounded repeat runs, shared Work timer cap, two owner-armed events, stale-arm guard, expiry and unchanged round.")
}

func TestLocalDiscussionRoundWaitsForOwnerAndInstallationCapacity(t *testing.T) {
	store, err := worksqlite.Open(t.Context(), dataDir(t), testClock())
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore(t, store)
	ownerA := discussionFixture{t: t, service: localdiscussion.New(store), room: "owner-a-room", owner: "owner-a"}
	ownerB := ownerA
	ownerB.room, ownerB.owner = "owner-b-room", "owner-b"
	post := localdiscussionv1.Call{Action: "human_post", Text: "Accepted under round capacity."}
	for _, f := range []discussionFixture{ownerA, ownerB} {
		f.seed(15, 0)
		if out := f.do(f.owner, "human", post, nil); out.Status != "posted" {
			t.Fatalf("could not fill available launch slots: %+v", out)
		}
	}
	ownerWaiting := ownerA
	ownerWaiting.room = "same-owner"
	ownerWaiting.seed(2, 0)
	if out := ownerWaiting.do(ownerA.owner, "post", post, nil); out.Status != "posted_waiting_capacity" {
		t.Fatalf("owner cap did not hold the complete two-agent launch set: %+v", out)
	}
	ownerC := ownerA
	ownerC.room, ownerC.owner = "owner-c-room", "owner-c"
	ownerC.seed(3, 0)
	if out := ownerC.do(ownerC.owner, "post", post, nil); out.Status != "posted_waiting_capacity" {
		t.Fatalf("installation cap did not hold an admitted human contribution: %+v", out)
	}
	view := ownerC.do(ownerC.owner, "view", localdiscussionv1.Call{Action: "view"}, nil).Snapshot
	if view == nil || !view.WaitingCapacity || len(view.Messages) != 1 || view.Messages[0].ActorID != ownerC.owner || view.RLeft != 1 {
		t.Fatalf("capacity erased the human event or replaced R: %+v", view)
	}
	if out := ownerC.do("agent-0", "before-capacity", localdiscussionv1.Call{Action: "claim_turn"}, nil); out.Task != nil {
		t.Fatalf("a partial round was issued at the installation cap: %+v", out)
	}
	ownerB.do(ownerB.owner, "free-one", localdiscussionv1.Call{Action: "revoke", MemberID: "agent-0"}, nil)
	for _, agent := range []string{"agent-0", "agent-1", "agent-2"} {
		got := ownerC.do(agent, "after-capacity", localdiscussionv1.Call{Action: "claim_turn"}, nil).Task
		if got == nil || got.Round != 0 || got.RLeft != 1 || got.CycleID != view.CycleID {
			t.Fatalf("the accepted contribution did not release a complete round after capacity was available: %+v", got)
		}
	}
	t.Log("Owner and installation admission preserved a human post and later materialized the entire initial round with its original R.")
}
