package workruntime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Tests of the wiring of the cooperation protocol on the host (IMPL-067 10E-3): the table of the action schemas, the actions
// accept_part, assign and obstacle, Settle after every command, the hold of the whole work and the clock of the host.

// TestSchemaTableKindByAction is K121: an explicit table, kind by action, that refuses by default.
func TestSchemaTableKindByAction(t *testing.T) {
	all := []string{
		workbridgev1.ActionSubmit, workbridgev1.ActionAsk, workbridgev1.ActionDelegate, workbridgev1.ActionProposeHandover,
		workbridgev1.ActionAcceptHandover, workbridgev1.ActionReviewVerdict, workbridgev1.ActionContinue, workbridgev1.ActionWait,
		workbridgev1.ActionAnswer, workbridgev1.ActionAcceptRequest, workbridgev1.ActionAcceptPart, workbridgev1.ActionAssign,
		workbridgev1.ActionObstacle, workbridgev1.ActionObserve, workbridgev1.ActionStatus, workbridgev1.ActionRetask,
		workbridgev1.ActionReleaseBox,
	}
	v1 := []string{
		workbridgev1.ActionSubmit, workbridgev1.ActionAsk, workbridgev1.ActionDelegate, workbridgev1.ActionProposeHandover,
		workbridgev1.ActionAcceptHandover, workbridgev1.ActionReviewVerdict,
	}
	v2 := append(append([]string{}, v1...), workbridgev1.ActionContinue, workbridgev1.ActionWait, workbridgev1.ActionAnswer,
		workbridgev1.ActionAcceptRequest, workbridgev1.ActionAcceptPart)
	coop1 := append(append([]string{}, v2...), workbridgev1.ActionAssign, workbridgev1.ActionObstacle, workbridgev1.ActionObserve, workbridgev1.ActionStatus, workbridgev1.ActionRetask)
	allowed := map[string][]string{
		"": v1, work.SchemaKindV1: v1, work.SchemaKindV2: v2, work.SchemaKindCoop1: coop1,
		work.SchemaKindCoop2:    append(append([]string{}, coop1...), workbridgev1.ActionReleaseBox),
		work.SchemaKindCoop3:    append(append([]string{}, coop1...), workbridgev1.ActionReleaseBox, workbridgev1.ActionNoteDecision, workbridgev1.ActionReviseDecisions),
		work.SchemaKindAmbient1: {workbridgev1.ActionSubmit},
	}
	for kind, want := range allowed {
		for _, a := range all {
			err := allowedBySchema(kind, workbridgev1.Action{Action: a})
			if slices.Contains(want, a) && err != nil {
				t.Errorf("schema %q refuses %s: %v", kind, a, err)
			}
			if !slices.Contains(want, a) && !errors.Is(err, errActionOutput) {
				t.Errorf("schema %q allows %s (%v)", kind, a, err)
			}
		}
	}
	// Messages: v2 and coop1 only; the ambient never sends one (INV-10).
	msg := []workbridgev1.Message{{To: "rev", Kind: workbridgev1.MessageNote, Text: "n"}}
	for kind, ok := range map[string]bool{"": false, work.SchemaKindV1: false, work.SchemaKindV2: true, work.SchemaKindCoop1: true, work.SchemaKindAmbient1: false} {
		err := allowedBySchema(kind, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Messages: msg})
		if (err == nil) != ok {
			t.Errorf("schema %q with a message: %v, want allowed=%v", kind, err, ok)
		}
	}
	// A kind the table does not know allows nothing.
	if err := allowedBySchema("v9", workbridgev1.Action{Action: workbridgev1.ActionSubmit}); !errors.Is(err, errActionOutput) {
		t.Errorf("an unknown kind allows submit: %v", err)
	}
}

// TestActionBoundsOfTheCooperatorActions: the bounds of assignments are checked at the wire, before any state is read.
func TestActionBoundsOfTheCooperatorActions(t *testing.T) {
	many := make([]workbridgev1.Assignment, workbridgev1.MaxAssignmentsPerTurn+1)
	for i := range many {
		many[i] = workbridgev1.Assignment{ItemID: "i", AssigneeID: "p"}
	}
	cases := map[string]workbridgev1.Action{
		"more than the bound":       {Action: workbridgev1.ActionAssign, Assignments: many},
		"assign without assignment": {Action: workbridgev1.ActionAssign},
		"assignment without item":   {Action: workbridgev1.ActionAssign, Assignments: []workbridgev1.Assignment{{AssigneeID: "p"}}},
		"assignment without person": {Action: workbridgev1.ActionAssign, Assignments: []workbridgev1.Assignment{{ItemID: "i"}}},
		"assignments of a submit":   {Action: workbridgev1.ActionSubmit, Text: "x", Assignments: []workbridgev1.Assignment{{ItemID: "i", AssigneeID: "p"}}},
		"accept_part without part":  {Action: workbridgev1.ActionAcceptPart},
		"obstacle without text":     {Action: workbridgev1.ActionObstacle, ItemID: "i"},
		"item id with a NUL":        {Action: workbridgev1.ActionAcceptPart, ItemID: "i\x00"},
	}
	for name, a := range cases {
		if err := checkAction(a); !errors.Is(err, errActionOutput) {
			t.Errorf("%s: %v, want an invalid action output", name, err)
		}
	}
	ok := workbridgev1.Action{Action: workbridgev1.ActionAssign, Assignments: many[:workbridgev1.MaxAssignmentsPerTurn]}
	if err := checkAction(ok); err != nil {
		t.Errorf("the bound itself is refused: %v", err)
	}
	if n := normalizeAction(workbridgev1.Action{Action: workbridgev1.ActionAcceptPart, ItemID: "p1", Text: "stray", Assignments: nil}); n.ItemID != "p1" || n.Text != "" {
		t.Errorf("accept_part normalized to %+v", n)
	}
}

// settleDev reports the failed attempt of the execution request with the reason.
func (r *rig) fail(t *testing.T, exec, reason string) {
	t.Helper()
	_, err := r.results.Execute(context.Background(), ResultRequest{
		WorkID: testWorkID, Report: workstate.ExecutionReport{ExecutionRequestID: exec, Status: workstate.ExecutionFailed, Reason: reason},
	})
	if err != nil {
		t.Fatalf("fail %s: %v", exec, err)
	}
}

func signalsOfKind(st work.State, kind work.SignalKind) []work.Signal {
	var out []work.Signal
	for _, g := range st.Signals {
		if g.Kind == kind {
			out = append(out, g)
		}
	}
	return out
}

// TestSettleFollowsTheCommandOnce (K122): two failures of an item with the same reason raise S1 in the transaction of the
// second report, once; a later command that changes nothing adds no signal, and a work without cooperation has none.
func TestSettleFollowsTheCommandOnce(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, true)
	exec := r.startDev(t)
	r.fail(t, exec, "tool crashed")
	if n := len(r.st.states[testWorkID].Signals); n != 0 {
		t.Fatalf("one failure raised %d signals", n)
	}
	r.run(t)
	exec = r.execOf(t, "item-1")
	r.fail(t, exec, "tool crashed")
	st := r.st.states[testWorkID]
	s1 := signalsOfKind(st, work.SignalRepeatedFailure)
	if len(s1) != 1 || s1[0].ItemID != "item-1" || s1[0].Detail != "tool crashed" || len(st.Signals) != 1 {
		t.Fatalf("signals = %+v, want one repeated failure of item-1", st.Signals)
	}
	// The same report again is a receipt replay, and a command with nothing to change adds nothing.
	r.fail(t, exec, "tool crashed")
	r.schedule(t)
	if len(r.st.states[testWorkID].Signals) != 1 {
		t.Fatalf("signals after a replay = %+v", r.st.states[testWorkID].Signals)
	}

	off := newRig()
	off.registerCoopWork(t, false)
	e := off.startDev(t)
	off.fail(t, e, "tool crashed")
	off.run(t)
	off.fail(t, off.execOf(t, "item-1"), "tool crashed")
	if n := len(off.st.states[testWorkID].Signals); n != 0 {
		t.Fatalf("a work without cooperation has %d signals", n)
	}
}

// TestAcceptPartFromTheWire (K119, D-118): dev delegates a part, rev submits it, Settle opens the inbox item of dev with the
// notice, and dev closes the part with accept_part from that item, with no command of the owner.
func TestAcceptPartFromTheWire(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, true)
	exec := r.startDev(t)
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{
		Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{Goal: "check the diff", AssigneeID: "rev"}},
	})); err != nil {
		t.Fatal(err)
	}
	parts := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.ParentID == "item-1" })
	if len(parts) != 1 {
		t.Fatalf("parts = %+v", parts)
	}
	part := parts[0].ID
	r.run(t)
	if _, err := r.report(t, r.execOf(t, part), action(t, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "the diff is fine"})); err != nil {
		t.Fatal(err)
	}
	st := r.st.states[testWorkID]
	if notice := signalsOfKind(st, work.SignalPartSubmitted); len(notice) != 1 || notice[0].To != "dev" || notice[0].ItemID != part {
		t.Fatalf("notice = %+v, want one part_submitted to dev", st.Signals)
	}
	inbox := itemsWhere(st, func(it work.Item) bool { return it.Kind == work.ItemKindInbox && it.AssigneeID == "dev" })
	if len(inbox) != 1 {
		t.Fatalf("inbox of dev = %+v, want one opened by the notice", inbox)
	}
	r.run(t)
	inboxExec := r.execOf(t, inbox[0].ID)
	out, err := r.report(t, inboxExec, action(t, workbridgev1.Action{Action: workbridgev1.ActionAcceptPart, ItemID: part}))
	if err != nil || !out.Receipt.Applied {
		t.Fatalf("accept_part: applied=%v err=%v", out.Receipt.Applied, err)
	}
	// The line the action ends its attempt with is marked as the line of that action (IMPL-071 N31).
	if res := r.attemptOf(t, inboxExec).Result; res == nil || res.ServiceAction != "accepted_part" || res.Text != "Accepted part "+part+"." {
		t.Fatalf("the result of accept_part = %+v, want the line of accepted_part", res)
	}
	if it := r.item(t, part); it.State != work.ItemDone {
		t.Fatalf("part is %s, want done", it.State)
	}
	if it := r.item(t, inbox[0].ID); it.FailureReason != "" {
		t.Fatalf("inbox item = %s/%q", it.State, it.FailureReason)
	}
}

// TestServiceActionMarksOnlyTheLineOfTheAction (IMPL-071 N31): the result of an action of the cooperator is marked with its action,
// and a result in a participant's own words is not, however alike its words are to the line of an action.
func TestServiceActionMarksOnlyTheLineOfTheAction(t *testing.T) {
	r, exec := cooperatorRig(t)
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionAssign, Assignments: []workbridgev1.Assignment{{ItemID: "g1", AssigneeID: "carol"}}})); err != nil {
		t.Fatal(err)
	}
	if res := r.attemptOf(t, exec).Result; res == nil || res.ServiceAction != "assigned" || res.Text != "Assigned 1 item(s)." {
		t.Fatalf("the result of assign = %+v, want the line of assigned", res)
	}

	r, exec = cooperatorRig(t)
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "Assigned 1 item(s)."})); err != nil {
		t.Fatal(err)
	}
	if res := r.attemptOf(t, exec).Result; res == nil || res.ServiceAction != "" || res.Text != "Assigned 1 item(s)." {
		t.Fatalf("the result of a submit alike in words = %+v, want the same words and no service action", res)
	}
}

// cooperatorRig builds the state of a work whose cooperator holds two items, c1 and c2, with g1 delegated to bob below c1,
// and returns the execution request of the open attempt of the cooperator on c2 (schema coop1).
func cooperatorRig(t *testing.T) (r *rig, exec string) {
	t.Helper()
	r = newRig()
	s, _, _, err := work.State{}.RegisterWork(work.RegisterWorkInput{CommandRef: "reg", Origin: threadcore.OriginSystem, Work: work.Work{
		ID: testWorkID, OwnerID: "owner", RepresentativeID: "alice", ConfigRevision: "r1", Coop: true,
		Participants: []work.Participant{
			{ID: "alice", AgentID: "agent-a"},
			{ID: "bob", AgentID: "agent-b"},
			{ID: "carol", AgentID: "agent-c"},
			{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator},
		},
		Limits: work.Limits{MaxParallelPerParticipant: 4, MaxAttempts: 3},
	}})
	if err != nil {
		t.Fatal(err)
	}
	step := func(next work.State, _ []work.Event, _ []work.Outgoing, err error) work.State {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	for _, id := range []string{"x", "y"} {
		s = step(s.AcceptMessage(work.AcceptMessageInput{CommandRef: "m-" + id, Origin: threadcore.OriginHuman, ItemID: id, MessageID: "m-" + id, AuthorID: "owner", Text: "t", AddressedTo: "alice"}))
	}
	s = step(s.Schedule(work.ScheduleInput{CommandRef: "s1", Origin: threadcore.OriginSystem, ParticipantID: "alice", Attempts: []work.AttemptSlot{{AttemptID: "a1", ExecutionRequestID: "e1"}, {AttemptID: "a1b", ExecutionRequestID: "e1b"}}}))
	s = step(s.Delegate(work.DelegateInput{CommandRef: "d1", Origin: threadcore.OriginAgent, ExecutionRequestID: "e1", ChildItemID: "c1", TargetID: work.CooperatorID, Goal: "organise x"}))
	s = step(s.Delegate(work.DelegateInput{CommandRef: "d1b", Origin: threadcore.OriginAgent, ExecutionRequestID: "e1b", ChildItemID: "c2", TargetID: work.CooperatorID, Goal: "organise y"}))
	s = step(s.Schedule(work.ScheduleInput{CommandRef: "s2", Origin: threadcore.OriginSystem, ParticipantID: work.CooperatorID, NowMs: 1_000, Attempts: []work.AttemptSlot{{AttemptID: "a2", ExecutionRequestID: "e2"}, {AttemptID: "a3", ExecutionRequestID: "e3"}}}))
	s = step(s.Delegate(work.DelegateInput{CommandRef: "d2", Origin: threadcore.OriginAgent, ExecutionRequestID: "e2", ChildItemID: "g1", TargetID: "bob", Goal: "part"}))
	if snap, _ := s.AttemptSnapshot("e3"); snap.SchemaKind != work.SchemaKindCoop1 {
		t.Fatalf("the attempt of the cooperator has schema %q, want coop1", snap.SchemaKind)
	}
	r.st.states[testWorkID] = s
	return r, "e3"
}

// TestAssignFromTheWire (K121, K124): the cooperator names the executor of a part below its own item with an assign action;
// the role never changes and the cooperator never gives work to itself.
func TestAssignFromTheWire(t *testing.T) {
	assign := func(as ...workbridgev1.Assignment) string {
		return action(t, workbridgev1.Action{Action: workbridgev1.ActionAssign, Assignments: as})
	}
	r, exec := cooperatorRig(t)
	out, err := r.report(t, exec, assign(workbridgev1.Assignment{ItemID: "g1", AssigneeID: "carol"}))
	if err != nil || !out.Receipt.Applied {
		t.Fatalf("assign: applied=%v err=%v", out.Receipt.Applied, err)
	}
	if got := r.item(t, "g1"); got.AssigneeID != "carol" || got.State != work.ItemReady {
		t.Fatalf("g1 = %+v, want carol", got)
	}
	if att := r.attemptOf(t, exec); att.Outcome != work.OutcomeSubmitted || att.Result == nil {
		t.Fatalf("the turn of the cooperator = %+v, want a submitted result", att)
	}

	refused := map[string][]workbridgev1.Assignment{
		"another role":        {{ItemID: "g1", AssigneeID: "carol", Role: "analyst"}},
		"the cooperator":      {{ItemID: "g1", AssigneeID: work.CooperatorID}},
		"an unknown item":     {{ItemID: "ghost", AssigneeID: "carol"}},
		"an unknown person":   {{ItemID: "g1", AssigneeID: "ghost"}},
		"an item above c1":    {{ItemID: "c1", AssigneeID: "carol"}},
		"a good one then bad": {{ItemID: "g1", AssigneeID: "bob"}, {ItemID: "ghost", AssigneeID: "bob"}},
	}
	for name, as := range refused {
		r, exec := cooperatorRig(t)
		if _, err := r.report(t, exec, assign(as...)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		it := r.item(t, "g1")
		if it.AssigneeID != "bob" {
			t.Errorf("%s: g1 went to %q", name, it.AssigneeID)
		}
		if c2 := r.item(t, "c2"); c2.FailureReason != work.ReasonInvalidActionOutput {
			t.Errorf("%s: the turn ended %s/%q, want an invalid action output", name, c2.State, c2.FailureReason)
		}
	}
}

// TestObstacleFromTheWire (K123): the obstacle is a question to the person from the part of the cooperator, with its text; the
// item it names must exist.
func TestObstacleFromTheWire(t *testing.T) {
	r, exec := cooperatorRig(t)
	out, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionObstacle, Text: "the repository is read only", ItemID: "g1"}))
	if err != nil || !out.Receipt.Applied {
		t.Fatalf("obstacle: applied=%v err=%v", out.Receipt.Applied, err)
	}
	st := r.st.states[testWorkID]
	if len(st.Questions) != 1 || st.Questions[0].AskedBy != work.CooperatorID || st.Questions[0].AddressedTo != "" || st.Questions[0].Text != "the repository is read only" {
		t.Fatalf("questions = %+v, want one for the person from the cooperator", st.Questions)
	}
	if it := r.item(t, "c2"); it.State != work.ItemWaiting || it.WaitReason != work.WaitQuestion {
		t.Fatalf("c2 = %s/%s, want waiting for the answer", it.State, it.WaitReason)
	}

	r, exec = cooperatorRig(t)
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionObstacle, Text: "x", ItemID: "ghost"})); err != nil {
		t.Fatal(err)
	}
	if it := r.item(t, "c2"); it.FailureReason != work.ReasonInvalidActionOutput || len(r.st.states[testWorkID].Questions) != 0 {
		t.Fatalf("an obstacle about an unknown item: c2 %s/%q", it.State, it.FailureReason)
	}
}

// TestLimitsExhaustedHoldsTheWholeWorkUntilTheTick (K125): the answer pending with limits_exhausted:<t> holds the work, no
// attempt starts before t, and the tick lifts the hold at t. A work without cooperation, and a reason that is no moment,
// hold nothing.
func TestLimitsExhaustedHoldsTheWholeWorkUntilTheTick(t *testing.T) {
	clock := &stepClock{now: time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)}
	reset := clock.now.Add(time.Hour)
	setup := func(coop bool, reason string) *rig {
		r := newRig()
		r.registerCoopWork(t, coop)
		r.deliver.WithClock(clock)
		r.sched.WithClock(clock)
		r.send(t, "c1", "item-1", "dev", "build the feature")
		r.schedule(t)
		r.exec.startStatus, r.exec.reason = workstate.ExecutionPending, reason
		if _, err := r.deliver.Execute(context.Background()); err != nil {
			t.Fatal(err)
		}
		return r
	}

	r := setup(true, "limits_exhausted:"+reset.Format(time.RFC3339))
	st := r.st.states[testWorkID]
	if st.Hold == nil || st.Hold.UntilMs != reset.UnixMilli() || st.Hold.Reason != work.WorkHoldLimits {
		t.Fatalf("hold = %+v, want until %d", st.Hold, reset.UnixMilli())
	}
	if it := r.item(t, "item-1"); it.State != work.ItemRunning || it.WaitDetail != work.WorkHoldLimits || it.Attempts != 0 || len(st.Attempts) != 1 {
		t.Fatalf("item-1 = %s detail %q attempts %d (%d recorded)", it.State, it.WaitDetail, it.Attempts, len(st.Attempts))
	}
	if held := signalsOfKind(st, work.SignalWorkHeld); len(held) != 1 {
		t.Fatalf("signals = %+v, want one work_held", st.Signals)
	}
	// The pass again records nothing new.
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.st.states[testWorkID].Signals) != 1 || r.st.states[testWorkID].Hold.UntilMs != reset.UnixMilli() {
		t.Fatalf("a second pass changed the hold: %+v", r.st.states[testWorkID].Hold)
	}

	// No attempt starts while the hold stands.
	r.send(t, "c2", "item-2", "rev", "another")
	r.schedule(t)
	if n := len(r.st.states[testWorkID].Attempts); n != 1 {
		t.Fatalf("an attempt started under the hold: %d attempts", n)
	}
	tick := NewTick(r.st, r.ids, clock)
	if _, err := tick.Execute(context.Background(), testWorkID); err != nil || r.st.states[testWorkID].Hold == nil {
		t.Fatalf("a tick before the time lifted the hold (%v)", err)
	}
	clock.now = reset.Add(time.Second)
	if _, err := tick.Execute(context.Background(), testWorkID); err != nil {
		t.Fatal(err)
	}
	st = r.st.states[testWorkID]
	if st.Hold != nil {
		t.Fatalf("the hold stands after its time: %+v", st.Hold)
	}
	if it := r.item(t, "item-1"); it.WaitDetail != "" {
		t.Fatalf("item-1 still says %q", it.WaitDetail)
	}
	r.schedule(t)
	if n := len(r.st.states[testWorkID].Attempts); n != 2 {
		t.Fatalf("the other item did not start after the hold: %d attempts", n)
	}
	clock.now = time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

	for name, tc := range map[string]struct {
		coop   bool
		reason string
	}{
		"without cooperation": {false, "limits_exhausted:" + reset.Format(time.RFC3339)},
		"not a moment":        {true, "limits_exhausted:soon"},
		"not canonical":       {true, "limits_exhausted:" + reset.Format(time.RFC3339Nano) + "x"},
		"another reason":      {true, "no_host"},
	} {
		if h := setup(tc.coop, tc.reason).st.states[testWorkID].Hold; h != nil {
			t.Errorf("%s: hold = %+v", name, h)
		}
	}
}

// TestHostClockReachesTheQuestion (10E-3 item 4): an internal question asked through the command or the action carries the
// time of the host, from which it is overdue; without a clock it carries none.
func TestHostClockReachesTheQuestion(t *testing.T) {
	clock := &stepClock{now: time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)}
	want := clock.now.UnixMilli()

	r := newRig()
	r.registerCoopWork(t, true)
	r.cmd.WithClock(clock)
	exec := r.startDev(t)
	if res, err := r.command(t, "ask-1", "dev", threadcore.OriginAgent, work.AskInput{ExecutionRequestID: exec, QuestionID: "q1", Text: "which?", AddressedTo: "rev"}); err != nil || !res.Receipt.Applied {
		t.Fatalf("ask: %v", err)
	}
	if qs := r.st.states[testWorkID].Questions; len(qs) != 1 || qs[0].AskedAtMs != want {
		t.Fatalf("questions = %+v, want asked at %d", qs, want)
	}

	r = newRig()
	r.registerCoopWork(t, true)
	r.results.WithClock(clock)
	exec = r.startDev(t)
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "which?", AddressedTo: "rev"})); err != nil {
		t.Fatal(err)
	}
	if qs := r.st.states[testWorkID].Questions; len(qs) != 1 || qs[0].AskedAtMs != want {
		t.Fatalf("questions of the action = %+v, want asked at %d", qs, want)
	}

	r = newRig()
	r.registerCoopWork(t, true)
	exec = r.startDev(t)
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "which?", AddressedTo: "rev"})); err != nil {
		t.Fatal(err)
	}
	if qs := r.st.states[testWorkID].Questions; len(qs) != 1 || qs[0].AskedAtMs != 0 || strings.TrimSpace(qs[0].Text) == "" {
		t.Fatalf("questions without a clock = %+v, want none asked at a time", qs)
	}
}

// TestLimitsReasonParsing is the grammar of the moment: the canonical form of Core and nothing else.
func TestLimitsReasonParsing(t *testing.T) {
	good := "limits_exhausted:2026-10-13T12:05:00Z"
	if ms, ok := limitsExhausted(good, nil); !ok || ms != time.Date(2026, 10, 13, 12, 5, 0, 0, time.UTC).UnixMilli() {
		t.Errorf("limitsExhausted(%q) = %d, %v", good, ms, ok)
	}
	if ms, ok := limitsExhausted("", errors.New("held: "+good)); !ok || ms == 0 {
		t.Errorf("the reason of the error is not read: %d, %v", ms, ok)
	}
	for _, bad := range []string{"", "limits_exhausted", "limits_exhausted:", "limits_exhausted:soon", "limits_exhausted:2026-13-13T12:05:00Z", "limits_exhausted:2026-10-13T12:05:00+00:00", "capability_missing:x"} {
		if _, ok := limitsExhausted(bad, nil); ok {
			t.Errorf("limitsExhausted(%q) accepted", bad)
		}
	}
}

// TestALateReportDoesNotApplyItsAction (F9, K124): the owner stops c2 and then the report of its attempt comes in with an
// action that would act on the work, one that is valid for the cooperator on c1. The report is history: no assignment, no
// question, no message is applied, whichever action it carries. The same holds for a report of an attempt that already ended.
func TestALateReportDoesNotApplyItsAction(t *testing.T) {
	outputs := map[string]string{
		"assign":      action(t, workbridgev1.Action{Action: workbridgev1.ActionAssign, Assignments: []workbridgev1.Assignment{{ItemID: "g1", AssigneeID: "carol"}}}),
		"obstacle":    action(t, workbridgev1.Action{Action: workbridgev1.ActionObstacle, Text: "blocked", ItemID: "g1"}),
		"accept_part": action(t, workbridgev1.Action{Action: workbridgev1.ActionAcceptPart, ItemID: "g1"}),
		"messages": action(t, workbridgev1.Action{
			Action: workbridgev1.ActionSubmit, Text: "late", Messages: []workbridgev1.Message{{To: "bob", Kind: workbridgev1.MessageNote, Text: "n"}},
		}),
		"delegate": action(t, workbridgev1.Action{Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{Goal: "x", AssigneeID: "carol"}}}),
	}
	for name, output := range outputs {
		t.Run(name, func(t *testing.T) {
			r, exec := cooperatorRig(t)
			before := r.st.states[testWorkID]
			if _, err := r.command(t, "stop-c2", "owner", threadcore.OriginHuman, work.StopInput{ItemID: "c2", ActorID: "owner"}); err != nil {
				t.Fatalf("stop: %v", err)
			}
			if _, err := r.report(t, exec, output); err != nil {
				t.Fatal(err)
			}
			st := r.st.states[testWorkID]
			if got := r.item(t, "g1"); got.AssigneeID != "bob" || got.Revision != itemOf(before, "g1").Revision {
				t.Errorf("the late report changed g1: %+v", got)
			}
			if len(st.Questions) != 0 || len(st.PeerMessages) != 0 || len(st.Items) != len(before.Items) {
				t.Errorf("the late report applied its action: %d questions, %d messages, %d items (was %d)", len(st.Questions), len(st.PeerMessages), len(st.Items), len(before.Items))
			}
			if att := r.attemptOf(t, exec); att.Outcome == work.OutcomeOpen {
				t.Errorf("the attempt is still open: %+v", att)
			}
		})
	}

	// An attempt that already ended: its second report, under another reference, is history too.
	r, exec := cooperatorRig(t)
	assign := func(to string) string {
		return action(t, workbridgev1.Action{Action: workbridgev1.ActionAssign, Assignments: []workbridgev1.Assignment{{ItemID: "g1", AssigneeID: to}}})
	}
	if _, err := r.report(t, exec, assign("carol")); err != nil {
		t.Fatal(err)
	}
	p, err := prepareReportAt("late-1", workstate.ExecutionReport{ExecutionRequestID: exec, Status: workstate.ExecutionSucceeded, Result: assign("alice")}, 0)
	if err != nil {
		t.Fatal(err)
	}
	next, _, _, err := p.transition(r.st.states[testWorkID])
	if err != nil && !work.IsRefusal(err) {
		t.Fatalf("a second report of an ended attempt: %v", err)
	}
	if err != nil {
		next = r.st.states[testWorkID] // a refusal writes nothing
	}
	if got, _ := next.Item("g1"); got.AssigneeID != "carol" {
		t.Fatalf("g1 went to %q on the report of an ended attempt, want carol", got.AssigneeID)
	}
}

// itemOf returns the item of the state, or the zero item.
func itemOf(s work.State, id string) work.Item {
	it, _ := s.Item(id)
	return it
}

// coopTeamWork is coopWork with the cooperator among the participants, so the signals reach it and its coordination item
// runs.
func coopTeamWork() work.Work {
	w := coopWork(true)
	w.Participants = append(w.Participants, work.Participant{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator})
	return w
}

// runFor schedules and delivers the attempts of one participant.
func (r *rig) runFor(t *testing.T, participant string) {
	t.Helper()
	if _, err := r.sched.Execute(context.Background(), ScheduleRequest{WorkID: testWorkID, Origin: threadcore.OriginSystem, ParticipantID: participant}); err != nil {
		t.Fatalf("schedule %s: %v", participant, err)
	}
	if res, err := r.deliver.Execute(context.Background()); err != nil || len(res.Failed) != 0 {
		t.Fatalf("deliver: %+v %v", res.Failed, err)
	}
}

// idleCoordinationTurn makes an item of the participant fail twice with one reason, so S1 reaches the cooperator, and has the
// cooperator end its turn on its coordination item with a submit that moves nothing.
func (r *rig) idleCoordinationTurn(t *testing.T, participant, itemID string) {
	t.Helper()
	r.send(t, "m-"+itemID, itemID, participant, "work on "+itemID)
	for range 2 {
		r.runFor(t, participant)
		r.fail(t, r.execOf(t, itemID), "tool crashed")
	}
	coord := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool {
		return it.Kind == work.ItemKindCoordination && it.State == work.ItemReady
	})
	if len(coord) != 1 {
		t.Fatalf("coordination items ready after the signal = %+v", coord)
	}
	r.runFor(t, work.CooperatorID)
	if _, err := r.report(t, r.execOf(t, coord[0].ID), action(t, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "noted"})); err != nil {
		t.Fatal(err)
	}
	if it := r.item(t, coord[0].ID); it.State == work.ItemReady || it.State == work.ItemRunning {
		t.Fatalf("the coordination item is %s after the turn", it.State)
	}
}

// TestTheProgressOfTheCooperatorIsKeptWithoutNewEvents (F8, K123): the count of idle turns grows by one per turn that moved
// nothing, with no event of its own, so Settle's state is what the command keeps. The third turn pauses the coordination
// item, and a message of the person to the cooperator, accepted or clarified, lifts the pause.
func TestTheProgressOfTheCooperatorIsKeptWithoutNewEvents(t *testing.T) {
	clock := &stepClock{now: time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)}
	r := newRig()
	res, err := r.reg.Execute(context.Background(), RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: coopTeamWork()})
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("register: applied=%v err=%v", res.Receipt.Applied, err)
	}
	r.confirmRegistrations(t)
	r.sched.WithClock(clock)
	r.results.WithClock(clock)
	r.cmd.WithClock(clock)

	progress := func() work.CoopProgress {
		st, err := r.st.Load(context.Background(), testWorkID) // what a reload reads
		if err != nil {
			t.Fatal(err)
		}
		if st.Progress == nil {
			return work.CoopProgress{}
		}
		return *st.Progress
	}
	r.idleCoordinationTurn(t, "dev", "item-1")
	if p := progress(); p.Idle != 1 || p.Paused {
		t.Fatalf("after one idle turn: %+v, want Idle 1", p)
	}
	r.idleCoordinationTurn(t, "lead", "item-2")
	if p := progress(); p.Idle != 2 || p.Paused {
		t.Fatalf("after two idle turns: %+v, want Idle 2", p)
	}
	r.idleCoordinationTurn(t, "rev", "item-3")
	if p := progress(); !p.Paused {
		t.Fatalf("after three idle turns: %+v, want a pause", p)
	}
	if g := signalsOfKind(r.st.states[testWorkID], work.SignalNoProgress); len(g) != 1 || g[0].To != "" {
		t.Fatalf("no_progress = %+v, want one fact for the owner", g)
	}

	// A message of the person to the cooperator lifts the pause.
	r.send(t, "m-help", "item-h", work.CooperatorID, "please look at it")
	if p := progress(); p.Paused || p.Idle != 0 {
		t.Fatalf("after an accepted message: %+v, want the pause lifted", p)
	}

	// So does a clarified one: a message that names nobody is kept, and the owner then says it is for the cooperator.
	st := r.st.states[testWorkID]
	st.Progress = &work.CoopProgress{Idle: 3, Paused: true, Kinds: []work.SignalKind{work.SignalOverdue}}
	r.st.states[testWorkID] = st
	in := work.AcceptMessageInput{ItemID: "item-u", MessageID: "m-u", AuthorID: "human", Text: "someone, please", AddressedTo: "nobody"}
	if res, err := r.command(t, "m-u", "human", threadcore.OriginHuman, in); err != nil || !res.Receipt.Applied {
		t.Fatalf("keep: %v", err)
	}
	if p := progress(); !p.Paused {
		t.Fatalf("a kept message lifted the pause: %+v", p)
	}
	if _, err := r.command(t, "cl-u", "owner", threadcore.OriginHuman, work.ClarifyInput{ActorID: "owner", MessageID: "m-u", AddressedTo: work.CooperatorID, ItemID: "item-u"}); err != nil {
		t.Fatalf("clarify: %v", err)
	}
	if p := progress(); p.Paused || p.Idle != 0 {
		t.Fatalf("after a clarified message: %+v, want the pause lifted", p)
	}
}
