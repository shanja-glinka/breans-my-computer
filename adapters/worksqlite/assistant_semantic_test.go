package worksqlite_test

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func assistantAction(t *testing.T, req workleasev1.StartRequest, call, tool string, inputs ...workleasev1.InputOrigin) workconvv1.ActRequest {
	t.Helper()
	set := workleasev1.InputSetReceipt{
		ActionKey:        workleasev1.ActionKey{WorkID: workID, ExecutionRequestID: req.ExecutionRequestID, NativeTurnID: "native-turn", CallID: call},
		InputSetRevision: int64(len(inputs)), Inputs: inputs,
	}
	digest, err := set.SetDigest()
	if err != nil {
		t.Fatal(err)
	}
	set.Digest = digest
	return workconvv1.ActRequest{
		Header: wire.V1(), Scope: req.Scope, AgentID: req.Participant.AgentID, ItemID: req.ItemID,
		ContextClass: req.Context.Class, InputSet: set, StartDigest: req.RequestDigest, Tool: tool, Arguments: json.RawMessage(`{}`),
	}
}

func noChange(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
	return st, nil, nil, nil
}

func TestAssistantSteerAndMeaningfulFinalShareBarrier(t *testing.T) {
	f := openAssistantFixture(t)
	first := f.accept(t, 1)
	req := f.reserve(t, first)
	f.observeRunning(t, req)
	second, _ := assistantMessage(f.grant, 2)
	second.ItemID = first.ItemID
	resealAssistantInput(t, &second)
	steerText := workleasev1.LocalInput{Text: "steer question"}
	steerDigest, err := steerText.InputDigest()
	if err != nil {
		t.Fatal(err)
	}
	steerText.Digest = steerDigest
	intent := workleasev1.SteerIntent{
		Header: wire.V1(), Attempt: req.Attempt, Input: second.Origin,
		NativeTurnID: "native-turn", InputSetRevision: 1, WriteGeneration: 1, Context: req.Context,
		LocalVersion: workleasev1.LocalInputVersion, Payload: &steerText,
		Writer: &workleasev1.NativeWriter{Provider: "claude", ProcessGeneration: 1, SessionID: "session", RequestID: "steer-2"},
	}
	if err := f.store.ReserveAssistantSteer(t.Context(), second, intent, "linked-fingerprint"); err != nil {
		t.Fatal(err)
	}
	old := assistantAction(t, req, "old", "silent", first.Origin)
	if ack, err := f.store.CommitAssistantFinal(t.Context(), old, nil, noChange); err != nil || ack.Outcome != "input_not_settled" {
		t.Fatalf("final won over unresolved steer: %+v %v", ack, err)
	}
	digest, err := workleasev1.DigestOf(intent)
	if err != nil {
		t.Fatal(err)
	}
	receipt := workleasev1.SteerReceipt{
		Header: wire.V1(), ExecutionRequestID: req.ExecutionRequestID,
		InputID: intent.Input.InputID, NativeTurnID: intent.NativeTurnID, IntentDigest: digest, Revision: 1, Outcome: workleasev1.WrittenWaitingInput,
		LocalVersion: workleasev1.LocalInputVersion, InputDigest: steerText.Digest,
	}
	if ack, err := f.store.ObserveAssistantSteer(t.Context(), intent, receipt, nil); err != nil || ack.InputID != "" {
		t.Fatalf("pipe write acknowledged as applied: %+v %v", ack, err)
	}
	f.reopen(t)
	receipt.Revision++
	receipt.Outcome = workleasev1.ContinuedAfterBoundary
	receipt.RawOrder = &workleasev1.RawOrder{
		Provider: "claude", SessionID: "session", ProcessGeneration: 1, RequestID: "steer-2",
		InputID: intent.Input.InputID, NativeTurnID: intent.NativeTurnID, BoundaryOrdinal: 5, BoundaryFrame: "result",
		AcceptedOrdinal: 6, AcceptedFrame: "command_lifecycle:started", UsedOrdinal: 7, UsedFrame: "assistant",
		UsedInputDigest: steerText.Digest,
	}
	if ack, err := f.store.ObserveAssistantSteer(t.Context(), intent, receipt, noChange); err != nil || !ack.Matches(second) {
		t.Fatalf("verified continuation did not settle existing input: %+v %v", ack, err)
	}
	if got := countRows(t, f.dir, "SELECT count(*) FROM assistant_steers WHERE disposition='continued'"); got != 1 {
		t.Fatalf("continued input classified as an in-turn steer: %d", got)
	}
	if ack, err := f.store.CommitAssistantFinal(t.Context(), old, nil, noChange); err != nil || ack.Outcome != "input_revision_changed" {
		t.Fatalf("old basis still accepted after steer: %+v %v", ack, err)
	}
	newAction := assistantAction(t, req, "new", "silent", first.Origin, second.Origin)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if ack, err := f.store.CommitAssistantFinal(t.Context(), newAction, nil, noChange); err != nil || !ack.Matches(newAction) || ack.Outcome != "applied" {
				t.Errorf("exact semantic replay: %+v %v", ack, err)
			}
		})
	}
	wg.Wait()
	third, _ := assistantMessage(f.grant, 3)
	third.ItemID = first.ItemID
	resealAssistantInput(t, &third)
	intent.Input, intent.InputSetRevision = third.Origin, 2
	if err := f.store.ReserveAssistantSteer(t.Context(), third, intent, "third"); !errors.Is(err, worksqlite.ErrAssistantOrder) {
		t.Fatalf("steer staged after final: %v", err)
	}
	if got := countRows(t, f.dir, "SELECT count(*) FROM receipts WHERE command_id LIKE 'assistant-final:%'"); got != 1 {
		t.Fatalf("semantic transition ran %d times", got)
	}
}

func assistantCandidate(t *testing.T, req workconvv1.ActRequest) workconvv1.Candidate {
	t.Helper()
	message := workconvv1.VisibleWorkMessageV1{
		WorkID: workID, ConversationID: req.Scope.ConversationID, ItemID: req.ItemID, InputSet: req.InputSet,
		Author: workconvv1.RenderAuthor{ID: "agent-1", Label: "Representative"}, Representative: workconvv1.RenderAuthor{ID: "agent-1", Label: "Representative"},
		Audience: []string{"owner"}, TextID: "private-text", Kind: workconvv1.WorkFinal, Thread: "completed", Conversation: "completed",
		AttachmentIDs: []string{}, Affect: &workconvv1.RenderAffect{Version: "affect/v1", Emotion: "neutral"},
	}
	digest, err := message.RenderDigest()
	if err != nil {
		t.Fatal(err)
	}
	preview := workconvv1.PreviewReceipt{
		Token: "preview", PolicyVersion: "render-v1", RightGeneration: 1, WriterGeneration: 1, ActionKey: req.InputSet.ActionKey,
		InputSetRevision: req.InputSet.InputSetRevision, InputSetDigest: req.InputSet.Digest, RenderDigest: digest,
	}
	preview.Digest, err = preview.PolicyDigest()
	if err != nil {
		t.Fatal(err)
	}
	scope := workconvv1.PublicationScope{
		WorkID: workID, ContainerID: req.Scope.ContainerID, ConversationID: req.Scope.ConversationID,
		PublicationEpoch: 1, BindingSnapshotID: "historical-binding",
	}
	return workconvv1.Candidate{
		PublicationScope: scope, ExecutionRequestID: req.InputSet.ActionKey.ExecutionRequestID,
		RenderDigest: digest, Preview: preview, Payload: message,
	}
}

func TestAssistantPublicationRejectsForeignReceiptAndReplaysAfterReopen(t *testing.T) {
	f := openAssistantFixture(t)
	input := f.accept(t, 1)
	req := f.reserve(t, input)
	running := f.observeRunning(t, req)
	action := assistantAction(t, req, "final", "say", input.Origin)
	c := assistantCandidate(t, action)
	action.Preview = &c.Preview
	if ack, err := f.store.CommitAssistantFinal(t.Context(), action, &c, noChange); err != nil || !ack.Matches(action) || ack.Outcome != "applied" {
		t.Fatalf("stage final: %+v %v", ack, err)
	}
	terminal := &workleasev1.LocalTerminalV1{
		Header: wire.V1(), ExecutionRequestID: req.ExecutionRequestID,
		NativeTurnID: "native-turn", ReportRevision: 1, EndState: workleasev1.Completed,
		FinalActionKey: &action.InputSet.ActionKey, FinalDigest: c.RenderDigest, ObservedUsage: &workleasev1.Usage{},
	}
	running.Version++
	running.Stage, running.Terminal = workleasev1.Terminal, terminal
	if err := f.store.ObserveAssistantState(t.Context(), req.Attempt, running, ""); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	rejection := workconvv1.RejectedReceipt{
		Header: wire.V1(), PublicationScope: c.PublicationScope, CandidateSeq: 11,
		TextID: c.Payload.TextID, ExecutionRequestID: c.ExecutionRequestID, FinalActionKey: action.InputSet.ActionKey,
		RenderDigest: c.RenderDigest, OutcomeRevision: 1, Disposition: workconvv1.RejectedDelivery, Reason: "render_mismatch",
	}
	if ack, err := f.store.ApplyWorkPublicationRejection(t.Context(), rejection); err != nil || !ack.Matches(rejection) {
		t.Fatalf("reject: %+v %v", ack, err)
	}
	f.reopen(t)
	if ack, err := f.store.ApplyWorkPublicationRejection(t.Context(), rejection); err != nil || !ack.Matches(rejection) {
		t.Fatalf("replay rejection: %+v %v", ack, err)
	}
	rejection.BindingSnapshotID = "new-binding"
	if _, err := f.store.ApplyWorkPublicationRejection(t.Context(), rejection); !errors.Is(err, worksqlite.ErrAssistantConflict) {
		t.Fatalf("new binding overwrote old rejection: %v", err)
	}
	visible := workconvv1.VisibleReceipt{
		Header: wire.V1(), PublicationScope: c.PublicationScope, CandidateSeq: 11,
		PublicationSeq: 3, TextID: c.Payload.TextID, Kind: c.Payload.Kind, MessageID: "published-message", RenderDigest: c.RenderDigest, PublicationRevision: 1,
	}
	if err := f.store.ConfirmAssistantPublication(t.Context(), visible); !errors.Is(err, worksqlite.ErrAssistantConflict) {
		t.Fatalf("second outcome displaced rejection: %v", err)
	}
}

func TestAssistantSplitBindsEachRootIndependently(t *testing.T) {
	f := openAssistantFixture(t)
	input := f.accept(t, 1)
	st, err := f.store.Load(t.Context(), workID)
	if err != nil {
		t.Fatal(err)
	}
	source, ok := st.Item(input.ItemID)
	if !ok {
		t.Fatal("missing source Item")
	}
	first := workconvv1.BindAssignment{Header: wire.V1(), Intent: workconvv1.AssignmentIntent{
		OwnerID: "owner", WorkID: workID,
		SourceInputID: input.Origin.InputID, Ordinal: 1,
	}, ItemID: "root-1", Understanding: "First request", Digest: workleasev1.Digest([]byte("First request"))}
	second := first
	second.Intent.Ordinal, second.ItemID, second.Understanding = 2, "root-2", "Second request"
	second.Digest = workleasev1.Digest([]byte(second.Understanding))
	offers := [2]workconvv1.BindAssignment{first, second}
	if err := f.store.ReserveAssistantRoots(t.Context(), f.grant.Scope, source.ID, source.Revision, offers); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if err := f.store.ReserveAssistantRoots(t.Context(), f.grant.Scope, source.ID, source.Revision, offers); err != nil {
		t.Fatal(err)
	}
	outbox, err := f.store.PendingAssistantAssignments(t.Context(), 5)
	if err != nil || len(outbox) != 2 || outbox[0] != first || outbox[1] != second {
		t.Fatalf("binding outbox: %+v %v", outbox, err)
	}
	exact := workconvv1.BindAck{BindAssignment: first, BindingRevision: 1, Outcome: "bound", AssignmentID: "assignment-1"}
	if err := f.store.ConfirmAssistantAssignment(t.Context(), second, exact); err == nil {
		t.Fatal("foreign ACK was accepted")
	}
	if err := f.store.ConfirmAssistantAssignment(t.Context(), first, exact); err != nil {
		t.Fatal(err)
	}
	st, err = f.store.Load(t.Context(), workID)
	if err != nil {
		t.Fatal(err)
	}
	gotOriginal, _ := st.Item(source.ID)
	gotFirst, _ := st.Item(first.ItemID)
	gotSecond, _ := st.Item(second.ItemID)
	if gotOriginal.State != work.ItemSplitInto || gotFirst.State != work.ItemReady || gotSecond.WaitReason != work.WaitAssistantBinding ||
		gotFirst.SourceMessageID != gotSecond.SourceMessageID || len(st.Items) != 3 {
		t.Fatalf("split or binding leaked across roots: %+v %+v %+v", gotOriginal, gotFirst, gotSecond)
	}
	planWake := workconvv1.WakeRequest{
		Header: wire.V1(), Scope: f.grant.Scope, Digest: workleasev1.Digest([]byte("wake-body")),
		Wake: workconvv1.WakeKey{
			WakeID: "wake-1", AssignmentID: exact.AssignmentID, ItemID: first.ItemID,
			PlanID: "plan", SlotID: "slot", PlanRevision: 1, PauseEpoch: 0, RunSeq: 1,
		},
	}
	wake := workconvv1.WakeAck{WakeRequest: planWake, TaskID: "work-wake-task", InputID: "wake-input", WorkSeq: 2}
	wakeInput := workbridgev1.WorkInput{
		Header: wire.V1(), Scope: f.grant.Scope, CommandID: "wake-command", Digest: wake.Digest,
		ItemID: first.ItemID, WakeID: wake.Wake.WakeID, Origin: workleasev1.InputOrigin{
			InputID: wake.InputID, WorkSeq: wake.WorkSeq, OwnerID: f.grant.Scope.OwnerID,
			SourceKind: workleasev1.AssignmentWake, RightGeneration: 1,
		},
	}
	if ack, err := f.store.ApplyAssistantWake(t.Context(), wakeInput, wake); err != nil || !sameInputAck(ack, wakeInput) {
		t.Fatalf("bound machine wake: %+v %v", ack, err)
	}
	f.reopen(t)
	if ack, err := f.store.ApplyAssistantWake(t.Context(), wakeInput, wake); err != nil || !sameInputAck(ack, wakeInput) {
		t.Fatalf("wake replay: %+v %v", ack, err)
	}
	if countRows(t, f.dir, "SELECT count(*) FROM messages") != 1 || countRows(t, f.dir, "SELECT count(*) FROM assistant_wakes") != 1 {
		t.Fatal("machine wake created a synthetic message or a second wake")
	}
}

func TestAssistantDirectRootDelegatesToCooperatorOnlyOnExplicitAction(t *testing.T) {
	config := sampleWork()
	config.Coop, config.Handoff = true, true
	config.Participants = append(config.Participants, work.Participant{
		ID: work.CooperatorID, AgentID: "agent-coop", Kind: work.ParticipantCooperator,
	})
	f := openAssistantFixtureWithWork(t, config)
	input := f.accept(t, 1)
	st, err := f.store.Load(t.Context(), workID)
	if err != nil {
		t.Fatal(err)
	}
	for _, signal := range st.Signals {
		if signal.Kind == work.SignalPersonMessage && signal.ItemID == input.ItemID {
			t.Fatalf("new representative root woke the cooperator: %+v", signal)
		}
	}
	req := f.reserve(t, input)
	running := f.observeRunning(t, req)
	action := assistantAction(t, req, "explicit-delegate", "delegate", input.Origin)
	action.Arguments = json.RawMessage(`{"goal":"Review the evidence"}`)
	var ack workconvv1.ActReceipt
	for range 2 {
		ack, err = workruntime.NewAssistantDelegation(f.store, testClock()).Execute(t.Context(), action)
		if err != nil || !ack.Matches(action) || ack.Outcome != "applied" {
			t.Fatalf("delegate: %+v %v", ack, err)
		}
		f.reopen(t)
	}
	// The handoff is the final of the local start: the host ends it Completed with the digest of its request (IMPL-083 phase 4).
	running.Version++
	running.Stage = workleasev1.Terminal
	running.Terminal = &workleasev1.LocalTerminalV1{
		Header: wire.V1(), ExecutionRequestID: req.ExecutionRequestID, NativeTurnID: "native-turn", ReportRevision: 1,
		EndState: workleasev1.Completed, FinalActionKey: &action.InputSet.ActionKey, FinalDigest: ack.RequestDigest, ObservedUsage: &workleasev1.Usage{},
	}
	if err := f.store.ObserveAssistantState(t.Context(), req.Attempt, running, ""); err != nil {
		t.Fatalf("Completed with the handoff: %v", err)
	}
	st, err = f.store.Load(t.Context(), workID)
	if err != nil {
		t.Fatal(err)
	}
	children := 0
	for _, item := range st.Items {
		if item.ParentID == input.ItemID && item.AssigneeID == work.CooperatorID {
			children++
		}
	}
	if children != 1 {
		t.Fatalf("delegate did not leave exactly one cooperator child: %+v", st.Items)
	}
}
