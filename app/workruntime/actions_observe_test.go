package workruntime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Tests of the wiring of the ambient and the status on the host (IMPL-067 10F-A): the actions observe and status of schema
// coop1, the one action of schema ambient1, and the record of the observation that reaches the cooperator alone.

// TestActionBoundsOfObserveAndStatus: the bounds of the two new actions are checked at the wire, before any state is read, and
// normalizeAction keeps only the fields of their kind.
func TestActionBoundsOfObserveAndStatus(t *testing.T) {
	cases := map[string]workbridgev1.Action{
		"observe without goal":        {Action: workbridgev1.ActionObserve, ItemID: "i"},
		"observe without item":        {Action: workbridgev1.ActionObserve, Text: "g"},
		"observe goal too long":       {Action: workbridgev1.ActionObserve, Text: strings.Repeat("g", workbridgev1.MaxObserveGoalBytes+1), ItemID: "i"},
		"observe negative since":      {Action: workbridgev1.ActionObserve, Text: "g", ItemID: "i", SinceSeq: -1},
		"observe goal with a NUL":     {Action: workbridgev1.ActionObserve, Text: "g\x00", ItemID: "i"},
		"status without text":         {Action: workbridgev1.ActionStatus, BasisSeq: 1},
		"status without basis":        {Action: workbridgev1.ActionStatus, Text: "s"},
		"status negative basis":       {Action: workbridgev1.ActionStatus, Text: "s", BasisSeq: -2},
		"status too long":             {Action: workbridgev1.ActionStatus, Text: strings.Repeat("s", workbridgev1.MaxStatusBytes+1), BasisSeq: 1},
		"status text not UTF-8":       {Action: workbridgev1.ActionStatus, Text: "s\xff", BasisSeq: 1},
		"status with an invalid byte": {Action: workbridgev1.ActionStatus, Text: "s\x00", BasisSeq: 1},
	}
	for name, a := range cases {
		if err := checkAction(a); !errors.Is(err, errActionOutput) {
			t.Errorf("%s: %v, want an invalid action output", name, err)
		}
	}
	for name, a := range map[string]workbridgev1.Action{
		"observe at its bounds":  {Action: workbridgev1.ActionObserve, Text: strings.Repeat("g", workbridgev1.MaxObserveGoalBytes), ItemID: "i"},
		"status at its bounds":   {Action: workbridgev1.ActionStatus, Text: strings.Repeat("s", workbridgev1.MaxStatusBytes), BasisSeq: 1},
		"observe from the start": {Action: workbridgev1.ActionObserve, Text: "g", ItemID: "i", SinceSeq: 0},
	} {
		if err := checkAction(a); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := normalizeAction(workbridgev1.Action{Action: workbridgev1.ActionObserve, Text: "g", ItemID: "i", SinceSeq: 4, BasisSeq: 9, Question: "stray"}); n.SinceSeq != 4 || n.BasisSeq != 0 || n.Question != "" || n.ItemID != "i" || n.Text != "g" {
		t.Errorf("observe normalized to %+v", n)
	}
	if n := normalizeAction(workbridgev1.Action{Action: workbridgev1.ActionStatus, Text: "s", BasisSeq: 9, SinceSeq: 4, ItemID: "stray"}); n.BasisSeq != 9 || n.SinceSeq != 0 || n.ItemID != "" || n.Text != "s" {
		t.Errorf("status normalized to %+v", n)
	}
	if n := normalizeAction(workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "t", SinceSeq: 4, BasisSeq: 9}); n.SinceSeq != 0 || n.BasisSeq != 0 {
		t.Errorf("a submit keeps a number: %+v", n)
	}
}

// TestOnlyCoop1TakesObserveAndStatus (K91): v1, v2 and ambient1 refuse the two actions, and the ambient takes the submit of its
// observation and nothing else.
func TestOnlyCoop1TakesObserveAndStatus(t *testing.T) {
	for _, kind := range []string{"", work.SchemaKindV1, work.SchemaKindV2, work.SchemaKindAmbient1} {
		for _, name := range []string{workbridgev1.ActionObserve, workbridgev1.ActionStatus} {
			if err := allowedBySchema(kind, workbridgev1.Action{Action: name}); !errors.Is(err, errActionOutput) {
				t.Errorf("schema %q takes %s (%v)", kind, name, err)
			}
		}
	}
	for _, name := range []string{workbridgev1.ActionObserve, workbridgev1.ActionStatus} {
		if err := allowedBySchema(work.SchemaKindCoop1, workbridgev1.Action{Action: name}); err != nil {
			t.Errorf("coop1 refuses %s: %v", name, err)
		}
	}
	rules, ok := schemaRulesFor(work.SchemaKindAmbient1)
	if !ok || len(rules.actions) != 1 || !rules.actions[workbridgev1.ActionSubmit] || rules.messages {
		t.Fatalf("the ambient1 rules = %+v, want the submit alone and no messages", rules)
	}
}

// observingRig is cooperatorRig with the ambient among the participants: the cooperator runs c2 (request e3) below which g1 of
// bob stands.
func observingRig(t *testing.T) (r *rig, exec string) {
	t.Helper()
	r, exec = cooperatorRig(t)
	st := r.st.states[testWorkID]
	st.Work.Participants = append(st.Work.Participants, work.Participant{ID: work.AmbientID, AgentID: "system:ambient-work", Kind: work.ParticipantAmbient})
	r.st.states[testWorkID] = st
	return r, exec
}

// TestObserveFromTheWire is W11 and INV-12: the cooperator's observe action creates the observation item of the ambient, the
// ambient runs it with schema ambient1 and its one action, and what it submits reaches the cooperator and nobody else.
func TestObserveFromTheWire(t *testing.T) {
	r, exec := observingRig(t)
	out, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionObserve, Text: "is g1 on track?", ItemID: "g1", SinceSeq: 2}))
	if err != nil || !out.Receipt.Applied {
		t.Fatalf("observe: applied=%v err=%v", out.Receipt.Applied, err)
	}
	st := r.st.states[testWorkID]
	obs := itemsWhere(st, func(it work.Item) bool { return it.Kind == work.ItemKindObservation })
	if len(obs) != 1 || obs[0].AssigneeID != work.AmbientID || obs[0].ObservesItemID != "g1" || obs[0].ObserveSinceSeq != 2 || obs[0].Goal != "is g1 on track?" || obs[0].State != work.ItemReady {
		t.Fatalf("observation items = %+v", obs)
	}
	if att := r.attemptOf(t, exec); att.Outcome != work.OutcomeSubmitted || att.Result == nil {
		t.Fatalf("the turn of the cooperator = %+v, want a submitted result", att)
	}

	// The same report again is a replay: the item is the one the command derived, kept once.
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionObserve, Text: "is g1 on track?", ItemID: "g1", SinceSeq: 2})); err != nil {
		t.Fatal(err)
	}
	if n := len(itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.Kind == work.ItemKindObservation })); n != 1 {
		t.Fatalf("a replay made %d observation items", n)
	}

	// The ambient runs it with the schema of the ambient.
	r.schedule(t)
	obsExec := r.execOf(t, obs[0].ID)
	snap, _ := r.st.states[testWorkID].AttemptSnapshot(obsExec)
	if snap.SchemaKind != work.SchemaKindAmbient1 || !snap.Schema {
		t.Fatalf("the attempt of the ambient = %+v, want schema ambient1", snap)
	}

	// Anything but the submit fails the attempt as an invalid action, and nothing is sent to anybody.
	for _, a := range []workbridgev1.Action{
		{Action: workbridgev1.ActionAsk, Question: "q", AddressedTo: "bob"},
		{Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{Goal: "g", AssigneeID: "bob"}}},
		{Action: workbridgev1.ActionObserve, Text: "again", ItemID: "g1"},
		{Action: workbridgev1.ActionStatus, Text: "mine", BasisSeq: 3},
		{Action: workbridgev1.ActionSubmit, Text: "ok", Messages: []workbridgev1.Message{{To: "bob", Kind: workbridgev1.MessageNote, Text: "hi"}}},
	} {
		rr, obsE := observingRig(t)
		if _, err := rr.report(t, obsE, action(t, workbridgev1.Action{Action: workbridgev1.ActionObserve, Text: "g", ItemID: "g1", SinceSeq: 2})); err != nil {
			t.Fatal(err)
		}
		rr.schedule(t)
		o := itemsWhere(rr.st.states[testWorkID], func(it work.Item) bool { return it.Kind == work.ItemKindObservation })[0]
		if _, err := rr.report(t, rr.execOf(t, o.ID), action(t, a)); err != nil {
			t.Fatalf("%s: %v", a.Action, err)
		}
		fin := rr.st.states[testWorkID]
		if got := rr.item(t, o.ID); got.FailureReason != work.ReasonInvalidActionOutput {
			t.Errorf("%s: the observation ended %s/%q, want an invalid action output", a.Action, got.State, got.FailureReason)
		}
		if len(fin.PeerMessages) != 0 || fin.Status != nil || len(fin.Questions) != 0 || len(signalsOfKind(fin, work.SignalObservation)) != 0 {
			t.Errorf("%s: the ambient left something: %+v", a.Action, fin)
		}
	}

	// Its one action reaches the cooperator alone.
	if _, err := r.report(t, obsExec, action(t, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "g1 waits for bob; unsure about the tests", Evidence: []string{"event 3"}})); err != nil {
		t.Fatal(err)
	}
	fin := r.st.states[testWorkID]
	got := signalsOfKind(fin, work.SignalObservation)
	if len(got) != 1 || got[0].To != work.CooperatorID || got[0].ItemID != obs[0].ID {
		t.Fatalf("observation signals = %+v", got)
	}
	if it := r.item(t, obs[0].ID); it.State != work.ItemDone {
		t.Fatalf("the observation is %s, want done by itself", it.State)
	}
	if len(fin.PeerMessages) != 0 || len(fin.Messages) != 2 {
		t.Fatalf("the observation reached a person or a participant: %d peer messages", len(fin.PeerMessages))
	}
	coord := itemsWhere(fin, func(it work.Item) bool {
		return it.Kind == work.ItemKindCoordination && it.AssigneeID == work.CooperatorID
	})
	if len(coord) != 1 {
		t.Fatalf("coordination items = %+v, want one that serves the record", coord)
	}
}

// TestObserveFromTheWireIsRefusedForAMember: a member's turn cannot ask for an observation, and the schema of a member never
// lists the action, so the output fails as an invalid action.
func TestObserveFromTheWireIsRefusedForAMember(t *testing.T) {
	r := newRig()
	r.registerCoopWork(t, true)
	exec := r.startDev(t)
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionObserve, Text: "g", ItemID: "item-1"})); err != nil {
		t.Fatal(err)
	}
	if it := r.item(t, "item-1"); it.FailureReason != work.ReasonInvalidActionOutput {
		t.Fatalf("item-1 = %s/%q, want an invalid action output", it.State, it.FailureReason)
	}
	// An action the schema does not list is no refusal of the domain: the attempt keeps no code.
	if att := r.attemptOf(t, exec); att.RefusalCode != "" {
		t.Fatalf("an action outside the schema keeps the code %q", att.RefusalCode)
	}
	r.run(t)
	if _, err := r.report(t, r.execOf(t, "item-1"), action(t, workbridgev1.Action{Action: workbridgev1.ActionStatus, Text: "s", BasisSeq: 1})); err != nil {
		t.Fatal(err)
	}
	if r.st.states[testWorkID].Status != nil {
		t.Fatal("a member published a status")
	}
}

// TestStatusFromTheWire is K92: the cooperator's status action publishes a version with the time of the host and the event it
// rests on; a basis the work does not have, a work without the protocol and a member's turn publish nothing.
func TestStatusFromTheWire(t *testing.T) {
	clock := &stepClock{now: time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)}
	r, exec := cooperatorRig(t)
	r.results.WithClock(clock)
	last := r.st.states[testWorkID].NextSeq - 1
	out, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionStatus, Text: "x is organised, y waits for bob", BasisSeq: last}))
	if err != nil || !out.Receipt.Applied {
		t.Fatalf("status: applied=%v err=%v", out.Receipt.Applied, err)
	}
	st := r.st.states[testWorkID]
	want := work.WorkStatus{Text: "x is organised, y waits for bob", BasisSeq: last, AuthorID: work.CooperatorID, AtMs: clock.now.UnixMilli(), Version: 1}
	if st.Status == nil || *st.Status != want {
		t.Fatalf("status = %+v, want %+v", st.Status, want)
	}
	if att := r.attemptOf(t, exec); att.Outcome != work.OutcomeSubmitted {
		t.Fatalf("the turn of the cooperator = %+v, want a submitted result", att)
	}

	for name, a := range map[string]workbridgev1.Action{
		"a basis after the last event": {Action: workbridgev1.ActionStatus, Text: "s", BasisSeq: last + 50},
		"no basis":                     {Action: workbridgev1.ActionStatus, Text: "s"},
	} {
		r, exec := cooperatorRig(t)
		r.results.WithClock(clock)
		if _, err := r.report(t, exec, action(t, a)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if r.st.states[testWorkID].Status != nil || r.item(t, "c2").FailureReason != work.ReasonInvalidActionOutput {
			t.Errorf("%s: status %+v, c2 %s/%q", name, r.st.states[testWorkID].Status, r.item(t, "c2").State, r.item(t, "c2").FailureReason)
		}
	}

	// Without the time of the host a status is an invalid action: it carries no time to keep.
	r, exec = cooperatorRig(t)
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionStatus, Text: "s", BasisSeq: 1})); err != nil {
		t.Fatal(err)
	}
	if r.st.states[testWorkID].Status != nil {
		t.Fatal("a status was kept without a time")
	}
}

// TestObserveRepeatIsAnIdleTurn (IMPL-067 F-010): the refusal of the domain to observe an item again while nothing moved the
// work is no invalid output of the model. The coordination turn that asked ends submitted with the reason as its result and
// moves nothing, so the turn is idle, the second idle turn pauses the coordination item and the owner is told once, and no
// second observation item was made. The state is read back from the store between the turns.
func TestObserveRepeatIsAnIdleTurn(t *testing.T) {
	clock := &stepClock{now: time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)}
	r := newRig()
	w := coopTeamWork()
	w.Participants = append(w.Participants, work.Participant{ID: work.AmbientID, AgentID: "system:ambient-work", Kind: work.ParticipantAmbient})
	w.Limits.NoProgressTurns = 2
	res, err := r.reg.Execute(context.Background(), RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: w})
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("register: applied=%v err=%v", res.Receipt.Applied, err)
	}
	r.confirmRegistrations(t)
	r.sched.WithClock(clock)
	r.results.WithClock(clock)
	r.cmd.WithClock(clock)

	// The cooperator holds item-h and gives a part of it to lead, which it may observe from then on.
	r.send(t, "m-item-h", "item-h", work.CooperatorID, "keep an eye on this")
	r.runFor(t, work.CooperatorID)
	delegate := action(t, workbridgev1.Action{Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{Goal: "do the part", AssigneeID: "lead"}}})
	if _, err := r.report(t, r.execOf(t, "item-h"), delegate); err != nil {
		t.Fatal(err)
	}
	parts := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.ParentID == "item-h" })
	if len(parts) != 1 {
		t.Fatalf("parts of item-h = %+v", parts)
	}
	part := parts[0].ID

	// S1 on item-1 reaches the cooperator, which asks the ambient to look at the part.
	r.send(t, "m-item-1", "item-1", "dev", "work on item-1")
	for range 2 {
		r.runFor(t, "dev")
		r.fail(t, r.execOf(t, "item-1"), "tool crashed")
	}
	coordItems := func() []work.Item {
		return itemsWhere(r.st.states[testWorkID], func(it work.Item) bool {
			return it.Kind == work.ItemKindCoordination && it.State == work.ItemReady
		})
	}
	observe := action(t, workbridgev1.Action{Action: workbridgev1.ActionObserve, Text: "how is the part going?", ItemID: part})
	coord := coordItems()
	if len(coord) != 1 {
		t.Fatalf("coordination items ready after the signal = %+v", coord)
	}
	r.runFor(t, work.CooperatorID)
	if _, err := r.report(t, r.execOf(t, coord[0].ID), observe); err != nil {
		t.Fatal(err)
	}
	obs := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.Kind == work.ItemKindObservation })
	if len(obs) != 1 {
		t.Fatalf("observation items = %+v, want the one that was asked", obs)
	}

	// The ambient answers, which wakes the cooperator, and the cooperator asks about item-1 again with nothing moved.
	r.runFor(t, work.AmbientID)
	if _, err := r.report(t, r.execOf(t, obs[0].ID), action(t, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "item-1 failed twice"})); err != nil {
		t.Fatal(err)
	}
	coord = coordItems()
	if len(coord) != 1 {
		t.Fatalf("coordination items ready after the observation = %+v", coord)
	}
	r.runFor(t, work.CooperatorID)
	exec := r.execOf(t, coord[0].ID)
	if _, err := r.report(t, exec, observe); err != nil {
		t.Fatal(err)
	}

	st, err := r.st.Load(context.Background(), testWorkID) // what a reload reads
	if err != nil {
		t.Fatal(err)
	}
	att := r.attemptOf(t, exec)
	if att.Outcome != work.OutcomeSubmitted || att.Result == nil || !strings.Contains(att.Result.Text, work.CodeObserveRepeat) || !strings.Contains(att.Result.Text, part) {
		t.Fatalf("the repeated request ended as %+v, want a submitted turn that says why", att)
	}
	if got := r.item(t, coord[0].ID); got.FailureReason == work.ReasonInvalidActionOutput {
		t.Fatalf("the repeated request failed the coordination item: %+v", got)
	}
	if n := len(itemsWhere(st, func(it work.Item) bool { return it.Kind == work.ItemKindObservation })); n != 1 {
		t.Fatalf("%d observation items, want the first one alone", n)
	}
	if st.Progress == nil || st.Progress.Idle != 2 || !st.Progress.Paused {
		t.Fatalf("progress = %+v, want two idle turns and a pause", st.Progress)
	}
	if g := signalsOfKind(st, work.SignalNoProgress); len(g) != 1 || g[0].To != "" {
		t.Fatalf("no_progress = %+v, want one fact for the owner", g)
	}
}

// TestObserveRepeatOutsideTheCoordinationItemStaysInvalid (F-010): a turn on an item of the cooperator's own is not counted by
// the domain, and a result there is the result of the item, so a repeated request fails the attempt as before.
func TestObserveRepeatOutsideTheCoordinationItemStaysInvalid(t *testing.T) {
	r, exec := observingRig(t)
	st := r.st.states[testWorkID]
	st.Progress = &work.CoopProgress{Idle: 1}
	st.Items = append(st.Items, work.Item{
		ID: "obs0", WorkID: testWorkID, AuthorID: work.CooperatorID, LeadID: work.AmbientID, AssigneeID: work.AmbientID, AddressedTo: work.AmbientID,
		Goal: "look", Kind: work.ItemKindObservation, State: work.ItemDone, Revision: 2, AcceptedSeq: st.NextSeq - 1, ObservesItemID: "g1",
	})
	r.st.states[testWorkID] = st
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionObserve, Text: "again", ItemID: "g1", SinceSeq: 2})); err != nil {
		t.Fatal(err)
	}
	if att := r.attemptOf(t, exec); att.Outcome != work.OutcomeFailed || att.FailureReason != work.ReasonInvalidActionOutput {
		t.Fatalf("the turn on a part of the cooperator ended as %+v, want an invalid action output", att)
	}
	// The refusal of the domain is kept as its code beside the reason, so the next turn shows the model why.
	if att := r.attemptOf(t, exec); att.RefusalCode != work.CodeObserveRepeat {
		t.Fatalf("the refused turn keeps the code %q, want %s", att.RefusalCode, work.CodeObserveRepeat)
	}
}
