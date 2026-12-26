package worksqlite_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type nativeRig struct {
	store   *worksqlite.Store
	skills  *workruntime.Skills
	binding workskillv1.Binding
	dir     string
	n       int
}

func newNativeRig(t *testing.T, flags ...func(*worksqlite.Store, context.Context, string) error) *nativeRig {
	t.Helper()
	r := &nativeRig{dir: dataDir(t)}
	r.store = openStore(t, r.dir)
	t.Cleanup(func() { closeStore(t, r.store) })
	r.skills = workruntime.NewSkills(r.store).WithClock(testClock())
	w := work.Work{ID: workID, OwnerID: "owner", ConfigRevision: "native-config", RepresentativeID: "lead", Coop: true, Participants: []work.Participant{{ID: "lead", AgentID: "agent-lead", Roles: []string{"member"}, DefaultRole: "member"}, {ID: "bob", AgentID: "agent-bob", Roles: []string{"member"}, DefaultRole: "member"}}, Roles: []work.RoleSpec{{Key: "member"}}, Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 5, ContinuesPerItem: 5}}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RegisterWork(work.RegisterWorkInput{CommandRef: "native-register", Origin: threadcore.OriginSystem, Work: w})
	})
	if err := r.store.SetCoop(context.Background(), workID); err != nil {
		t.Fatal(err)
	}
	for _, set := range flags {
		if err := set(r.store, context.Background(), workID); err != nil {
			t.Fatal(err)
		}
	}
	r.addTask(t, "root#+東京", "lead")
	r.addTask(t, "second-root", "lead")
	r.start(t, "lead", "native-a1", "native-ex1")
	r.binding = workskillv1.Binding{Ref: workskillv1.AttemptRef{WorkID: workID, ExecutionRequestID: "native-ex1"}, HostAttemptID: "host-attempt-1", HostFence: "fence-1", HostGeneration: 1}
	if _, err := r.skills.Open(context.Background(), r.binding, ports.WorkParticipantSkillsVersionV1, ports.WorkParticipantSkillsV1()); err != nil {
		t.Fatalf("open: %v", err)
	}
	return r
}

func (r *nativeRig) apply(t *testing.T, fn workstate.Transition) work.State {
	t.Helper()
	r.n++
	_, s, err := r.store.Apply(context.Background(), workID, fmt.Sprintf("fixture-%d", r.n), fmt.Sprintf("fixture-fp-%d", r.n), fn)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (r *nativeRig) addTask(t *testing.T, id, to string) {
	t.Helper()
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.AcceptMessage(work.AcceptMessageInput{CommandRef: "accept-" + id, Origin: threadcore.OriginHuman, AuthorID: "owner", ItemID: id, MessageID: "message-" + id, AddressedTo: to, Text: "primary task " + id})
	})
}

func (r *nativeRig) start(t *testing.T, who, attempt, execution string) work.State {
	t.Helper()
	return r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.Schedule(work.ScheduleInput{CommandRef: "schedule-" + attempt, Origin: threadcore.OriginSystem, ParticipantID: who, NowMs: 1000, Attempts: []work.AttemptSlot{{AttemptID: attempt, ExecutionRequestID: execution}}})
	})
}

func (r *nativeRig) load(t *testing.T) work.State {
	t.Helper()
	s, err := r.store.Load(context.Background(), workID)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (r *nativeRig) call(t *testing.T, id, op string, args any) workskillv1.Response {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	response, err := r.skills.Call(context.Background(), r.binding, workskillv1.Call{RequestID: id, Operation: op, Args: raw})
	if err != nil {
		t.Fatalf("%s: %v", op, err)
	}
	return response
}

func (r *nativeRig) prepare(t *testing.T, id string, a workbridgev1.Action) workskillv1.Response {
	t.Helper()
	raw, _ := json.Marshal(a)
	return r.call(t, id, workskillv1.OperationPrepare, workskillv1.PrepareArgs{RequestID: id, Action: raw})
}

func (r *nativeRig) report(t *testing.T, status workstate.ExecutionStatus, result, reason string) workruntime.ResultOutcome {
	t.Helper()
	got, err := workruntime.NewRecordResult(r.store).WithClock(testClock()).Execute(context.Background(), workruntime.ResultRequest{WorkID: workID, Report: workstate.ExecutionReport{ExecutionRequestID: r.binding.Ref.ExecutionRequestID, Status: status, Result: result, Reason: reason}})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestNativePendingKeepsCapacityAndCompletesOnceAcrossReopen(t *testing.T) {
	r := newNativeRig(t)
	sent := r.call(t, "send-1", workskillv1.OperationSend, workskillv1.SendArgs{RequestID: "send-1", To: "bob", Kind: "note", Text: "independent committed message"})
	if sent.Status != workskillv1.StatusApplied || sent.Effect != workskillv1.EffectCommitted {
		t.Fatalf("send %+v", sent)
	}
	delegate := workbridgev1.Action{Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{AssigneeID: "bob", Goal: "delegated primary task"}}}
	refused := r.prepare(t, "delegate-without-understanding", delegate)
	if refused.Status != workskillv1.StatusRefused || refused.Effect != workskillv1.EffectNone || refused.Code != "understanding_required" || refused.Field != "understanding" || len(refused.Recovery) == 0 {
		t.Fatalf("missing understanding: %+v", refused)
	}
	if replay := r.prepare(t, "delegate-without-understanding", delegate); replay.ReceiptID != refused.ReceiptID || replay.Code != refused.Code {
		t.Fatalf("refusal replay: %+v", replay)
	}
	delegate.Understanding = &workbridgev1.ActionUnderstanding{Summary: "I will send the updated schedule.", DoneWhen: []string{"The schedule shows the new start time."}}
	pending := r.prepare(t, "delegate-1", delegate)
	if pending.Status != workskillv1.StatusPending || pending.Effect != workskillv1.EffectNone {
		t.Fatalf("prepare %+v", pending)
	}
	s := r.start(t, "lead", "must-not-start", "must-not-execute")
	if len(s.Attempts) != 1 || len(s.Items) != 2 || len(s.PeerMessages) != 1 {
		t.Fatalf("prepare changed state: attempts=%d items=%d messages=%d", len(s.Attempts), len(s.Items), len(s.PeerMessages))
	}
	if err := r.skills.Close(context.Background(), r.binding); err != nil {
		t.Fatal(err)
	}
	closeStore(t, r.store)
	r.store = openStore(t, r.dir)
	r.skills = workruntime.NewSkills(r.store).WithClock(testClock())
	if s = r.load(t); len(s.Items) != 2 {
		t.Fatal("restart applied pending operation")
	}
	outcome := r.report(t, workstate.ExecutionSucceeded, "plain native summary; never Action JSON", "")
	if !outcome.Recorded {
		t.Fatal("completion not recorded")
	}
	s = r.load(t)
	if len(s.Items) != 3 || len(s.PeerMessages) != 2 {
		t.Fatalf("completion items/messages %d/%d", len(s.Items), len(s.PeerMessages))
	}
	note := s.PeerMessages[1]
	if !strings.HasPrefix(note.ID, work.UnderstandingIDPrefix) || note.To != "owner" || note.ItemID != s.Attempts[0].ItemID ||
		!strings.Contains(note.Text, delegate.Understanding.Summary) || !strings.Contains(note.Text, delegate.Understanding.DoneWhen[0]) {
		t.Fatalf("understanding note: %+v", note)
	}
	if child := s.Items[2]; child.AuthorID != "lead" || child.AssigneeID != "bob" || !strings.Contains(child.ID, "#0") {
		t.Fatalf("delegated child %+v", child)
	}
	if replay := r.report(t, workstate.ExecutionSucceeded, "plain native summary; never Action JSON", ""); !replay.Receipt.Replayed {
		t.Fatal("terminal replay reapplied")
	}
	s = r.load(t)
	if len(s.Items) != 3 || len(s.PeerMessages) != 2 {
		t.Fatal("duplicate child or note after replay")
	}
}

func TestNativeStableRequestsCanonicalJSONAndExactRejection(t *testing.T) {
	r := newNativeRig(t)
	call := workskillv1.Call{RequestID: "same", Operation: workskillv1.OperationSend, Args: json.RawMessage(`{"request_id":"same","to":"bob","kind":"note","text":"exact"}`)}
	first, err := r.skills.Call(context.Background(), r.binding, call)
	if err != nil {
		t.Fatal(err)
	}
	call.Args = json.RawMessage(" { \"text\": \"exact\", \"kind\":\"note\",\"to\":\"bob\",\"request_id\":\"same\" } ")
	second, err := r.skills.Call(context.Background(), r.binding, call)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(second)
	if string(a) != string(b) {
		t.Fatalf("reordered retry changed receipt: %s / %s", a, b)
	}
	call.Args = json.RawMessage(`{"request_id":"same","to":"bob","kind":"note","text":"changed"}`)
	if conflict, err := r.skills.Call(context.Background(), r.binding, call); err != nil || conflict.Status != workskillv1.StatusRefused || conflict.Code != "request_id_conflict" || conflict.Effect != workskillv1.EffectNone {
		t.Fatalf("changed payload: %+v %v", conflict, err)
	}
	refused := r.prepare(t, "bad-item", workbridgev1.Action{Action: workbridgev1.ActionAcceptPart, ItemID: "invented#+東京"})
	if refused.Status != workskillv1.StatusRefused || refused.Effect != workskillv1.EffectNone || refused.Code != "not_found" || refused.TargetID != "invented#+東京" || !strings.Contains(strings.Join(refused.Recovery, " "), "work_list") {
		t.Fatalf("wrong-ID refusal not actionable: %+v", refused)
	}
	list := r.call(t, "list-correct", workskillv1.OperationWorkList, workskillv1.WorkListArgs{RequestID: "list-correct", Kind: "tasks"})
	if list.Status != workskillv1.StatusApplied || !strings.Contains(string(list.Data), "root#+東京") {
		t.Fatalf("exact task IDs unavailable: %+v", list)
	}
	if corrected := r.prepare(t, "corrected-new-id", workbridgev1.Action{Action: workbridgev1.ActionContinue}); corrected.Status != workskillv1.StatusPending {
		t.Fatalf("cannot correct rejected action: %+v", corrected)
	}
	if len(r.load(t).PeerMessages) != 1 {
		t.Fatal("refused later action rolled back or duplicated immediate send")
	}
}

func TestNativeTerminalFailuresNeverApplyPreparedEffect(t *testing.T) {
	for _, status := range []workstate.ExecutionStatus{workstate.ExecutionFailed, workstate.ExecutionCancelled, workstate.ExecutionUnknownEffect} {
		t.Run(string(status), func(t *testing.T) {
			r := newNativeRig(t)
			prepared := r.prepare(t, "submit", workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "must not publish"})
			if prepared.Status != workskillv1.StatusPending {
				t.Fatalf("prepare %+v", prepared)
			}
			r.report(t, status, "", "executor failed")
			s := r.load(t)
			for _, a := range s.Attempts {
				if a.Result != nil {
					t.Fatalf("failed CLI published staged result: %+v", a)
				}
			}
		})
	}
	t.Run("stopped-success", func(t *testing.T) {
		r := newNativeRig(t)
		r.prepare(t, "submit", workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "must not publish"})
		r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.Stop(work.StopInput{CommandRef: "owner-stop", Origin: threadcore.OriginHuman, ActorID: "owner", ItemID: "root#+東京"})
		})
		r.report(t, workstate.ExecutionSucceeded, "summary", "")
		s := r.load(t)
		it, _ := s.Item("root#+東京")
		if it.State != work.ItemStopped {
			t.Fatalf("stop not confirmed: %+v", it)
		}
		for _, a := range s.Attempts {
			if a.Result != nil && a.Result.Text == "must not publish" {
				t.Fatal("stopped pending effect applied")
			}
		}
	})
}

func TestNativeNoFinalJSONFallbackAndCorrectionReceipts(t *testing.T) {
	r := newNativeRig(t)
	r.report(t, workstate.ExecutionSucceeded, `{"action":"submit","text":"must not parse"}`, "")
	s := r.load(t)
	for _, a := range s.Attempts {
		if a.Result != nil {
			t.Fatal("native turn fell back to final Action JSON")
		}
	}
	r.start(t, "lead", "native-a2", "native-ex2")
	binding := r.binding
	binding.Ref.ExecutionRequestID = "native-ex2"
	binding.HostAttemptID = "host-attempt-2"
	binding.HostFence = "fence-2"
	opened, err := r.skills.Open(context.Background(), binding, ports.WorkParticipantSkillsVersionV1, ports.WorkParticipantSkillsV1())
	if err != nil {
		t.Fatal(err)
	}
	if len(opened.RecentReceipts) == 0 || opened.RecentReceipts[0].Code != work.CodeNativeCompletionMissing {
		t.Fatalf("missing completion explanation: %+v", opened)
	}
	notice := opened.RecentReceipts[0]
	r.binding = binding
	got := r.call(t, "recover-last", workskillv1.OperationReceipt, workskillv1.ReceiptArgs{RequestID: "recover-last", OriginalRequestID: notice.RequestID, ReceiptID: notice.ReceiptID})
	if got.Status != workskillv1.StatusApplied || !strings.Contains(string(got.Data), work.CodeNativeCompletionMissing) {
		t.Fatalf("cannot recover previous exact receipt %+v", got)
	}
}

func TestNativeBoundScopeRejectsForeignFenceAndActorFields(t *testing.T) {
	r := newNativeRig(t)
	foreign := r.binding
	foreign.HostFence = "foreign-fence"
	response, err := r.skills.Call(context.Background(), foreign, workskillv1.Call{RequestID: "foreign", Operation: workskillv1.OperationRead, Args: json.RawMessage(`{"request_id":"foreign","operation":"list_tasks"}`)})
	if err != nil || response.Status != workskillv1.StatusRefused || response.Code != "native_binding_mismatch" {
		t.Fatalf("foreign fence %+v %v", response, err)
	}
	foreign.Ref.WorkID = "foreign-work"
	if _, err := r.skills.Call(context.Background(), foreign, workskillv1.Call{RequestID: "foreign-work", Operation: workskillv1.OperationRead, Args: json.RawMessage(`{"request_id":"foreign-work","operation":"list_tasks"}`)}); !errors.Is(err, workstate.ErrUnknownWork) {
		t.Fatalf("foreign Work %v", err)
	}
	response, err = r.skills.Call(context.Background(), r.binding, workskillv1.Call{RequestID: "spoof", Operation: workskillv1.OperationSend, Args: json.RawMessage(`{"request_id":"spoof","actor":"owner","to":"bob","kind":"note","text":"spoof"}`)})
	if err != nil || response.Status != workskillv1.StatusRefused || response.Code != "invalid_request" || len(r.load(t).PeerMessages) != 0 {
		t.Fatalf("actor injection %+v %v", response, err)
	}
}

func TestNativeLostOpenCanRetryOnlyWithTrustedNotStartedClose(t *testing.T) {
	t.Run("lost-open-before-launch", func(t *testing.T) {
		r := newNativeRig(t)
		// Open was persisted, but its reply was lost before the host launched any provider process.
		if err := r.skills.CloseUnstarted(context.Background(), r.binding); err != nil {
			t.Fatal(err)
		}
		closeStore(t, r.store)
		r.store = openStore(t, r.dir)
		r.skills = workruntime.NewSkills(r.store).WithClock(testClock())
		retry := r.binding
		retry.HostAttemptID = "host-attempt-retry"
		retry.HostFence = "new-fence"
		if _, err := r.skills.Open(context.Background(), retry, ports.WorkParticipantSkillsVersionV1, ports.WorkParticipantSkillsV1()); err != nil {
			t.Fatalf("same generation no-send retry blocked: %v", err)
		}
		old := r.call(t, "old-binding", workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "old-binding", Operation: "list_tasks"})
		if old.Status != workskillv1.StatusRefused {
			t.Fatalf("old binding regained authority: %+v", old)
		}
		r.binding = retry
		if got := r.call(t, "new-binding", workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "new-binding", Operation: "list_tasks"}); got.Status != workskillv1.StatusApplied {
			t.Fatalf("retry binding cannot read: %+v", got)
		}
	})
	t.Run("unknown-stop-is-not-no-send", func(t *testing.T) {
		r := newNativeRig(t)
		if err := r.skills.Close(context.Background(), r.binding); err != nil {
			t.Fatal(err)
		}
		if err := r.skills.CloseUnstarted(context.Background(), r.binding); err == nil {
			t.Fatal("unknown stop upgraded to a never-started proof")
		}
		for _, generation := range []int64{1, 2} {
			retry := r.binding
			retry.HostAttemptID = "retry"
			retry.HostFence = "retry"
			retry.HostGeneration = generation
			if _, err := r.skills.Open(context.Background(), retry, ports.WorkParticipantSkillsVersionV1, ports.WorkParticipantSkillsV1()); err == nil {
				t.Fatalf("unknown-stop binding replaced at generation %d", generation)
			}
		}
	})
}

func TestNativePreparedTargetsRevalidateAndCancelDoesNotApply(t *testing.T) {
	t.Run("changed-target", func(t *testing.T) {
		r := newNativeRig(t)
		if response := r.prepare(t, "prepared", workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "stale result"}); response.Status != workskillv1.StatusPending {
			t.Fatal(response)
		}
		r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.ProposeHandover(work.ProposeHandoverInput{CommandRef: "intervening-handover", Origin: threadcore.OriginAgent, ExecutionRequestID: r.binding.Ref.ExecutionRequestID, RecipientID: "bob"})
		})
		r.report(t, workstate.ExecutionSucceeded, "summary", "")
		s := r.load(t)
		for _, a := range s.Attempts {
			if a.Result != nil {
				t.Fatal("stale prepared result committed")
			}
		}
		r.start(t, "lead", "correct-a", "correct-ex")
		binding := r.binding
		binding.Ref.ExecutionRequestID = "correct-ex"
		binding.HostAttemptID = "correct-host"
		binding.HostFence = "correct-fence"
		open, err := r.skills.Open(context.Background(), binding, ports.WorkParticipantSkillsVersionV1, ports.WorkParticipantSkillsV1())
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, notice := range open.RecentReceipts {
			if notice.Code == work.CodeNativeIntentStale && notice.RequestID == "prepared" {
				found = true
			}
		}
		if !found {
			t.Fatalf("lost final rejection: %+v", open)
		}
	})
	t.Run("cancelled-pending", func(t *testing.T) {
		r := newNativeRig(t)
		pending := r.prepare(t, "old", workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "cancelled result"})
		r.call(t, "cancel", workskillv1.OperationCancel, workskillv1.CancelArgs{RequestID: "cancel"})
		receipt := r.call(t, "old-receipt", workskillv1.OperationReceipt, workskillv1.ReceiptArgs{RequestID: "old-receipt", OriginalRequestID: "old", ReceiptID: pending.ReceiptID})
		if !strings.Contains(string(receipt.Data), "prepared_cancelled") {
			t.Fatalf("cancellation receipt was not durable %+v", receipt)
		}
		r.prepare(t, "replacement", workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "replacement result"})
		r.report(t, workstate.ExecutionSucceeded, "summary", "")
		s := r.load(t)
		if s.Attempts[0].Result == nil || s.Attempts[0].Result.Text != "replacement result" {
			t.Fatalf("wrong prepared result %+v", s.Attempts)
		}
	})
	t.Run("provider-limit", func(t *testing.T) {
		r := newNativeRig(t)
		r.prepare(t, "pending-limit", workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "must not apply"})
		r.report(t, workstate.ExecutionFailed, "", "provider_limit:2026-11-05T15:40:00Z")
		s := r.load(t)
		it, _ := s.Item("root#+東京")
		if s.Hold == nil || it.Attempts != 0 || s.Attempts[0].Result != nil || s.Attempts[0].Outcome != work.OutcomeUnknownEffect {
			t.Fatalf("provider-limit semantics lost: item=%+v attempts=%+v hold=%+v", it, s.Attempts, s.Hold)
		}
	})
}

func TestNativeMessageBudgetCannotBeResetByIndependentCalls(t *testing.T) {
	r := newNativeRig(t)
	for i := range workskillv1.MaxMessagesPerAttempt + 1 {
		id := fmt.Sprintf("message-%d", i)
		response := r.call(t, id, workskillv1.OperationSend, workskillv1.SendArgs{RequestID: id, To: "bob", Kind: "note", Text: "bounded"})
		if i < workskillv1.MaxMessagesPerAttempt && response.Status != workskillv1.StatusApplied || i == workskillv1.MaxMessagesPerAttempt && (response.Code != "message_budget" || response.Effect != workskillv1.EffectNone) {
			t.Fatalf("message %d %+v", i, response)
		}
	}
	if len(r.load(t).PeerMessages) != workskillv1.MaxMessagesPerAttempt {
		t.Fatal("independent calls bypassed the turn message limit")
	}
}

func TestNativeEscapedSourceRefusesOversizedPageBeforeReceiptCoverage(t *testing.T) {
	r := newNativeRig(t)
	text := strings.Repeat("<", work.MaxTextBytes)
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.AcceptMessage(work.AcceptMessageInput{CommandRef: "escaped-source", Origin: threadcore.OriginHuman, AuthorID: "owner", ItemID: "escaped-goal", MessageID: "escaped-message", AddressedTo: "lead", Text: text})
	})
	large := r.call(t, "large-page", workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "large-page", Operation: "read_source", SourceKind: "item_goal", SourceID: "escaped-goal", MaxBytes: workskillv1.MaxReadPageBytes})
	if large.Status != workskillv1.StatusRefused || large.Code != "read_page_too_large" || large.Effect != workskillv1.EffectNone {
		t.Fatalf("oversized page not explicitly refused %+v", large)
	}
	small := r.call(t, "small-page", workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "small-page", Operation: "read_source", SourceKind: "item_goal", SourceID: "escaped-goal", MaxBytes: 8 << 10})
	var page work.NativeReadPage
	if err := json.Unmarshal(small.Data, &page); err != nil {
		t.Fatal(err)
	}
	if small.Status != workskillv1.StatusApplied || page.NextCursor == "" || page.Source.Blocks[0].Text != text[:8<<10] {
		t.Fatalf("smaller exact source page inaccessible %+v", small)
	}
}

func TestNativeLostAppliedReplyRecoversWithoutReceiptIDAndNeverGuessesReuse(t *testing.T) {
	r := newNativeRig(t)
	original := r.call(t, "lost-request", workskillv1.OperationSend, workskillv1.SendArgs{RequestID: "lost-request", To: "bob", Kind: "note", Text: "effect with lost reply"})
	r.report(t, workstate.ExecutionFailed, "", "CLI failed after the applied reply was lost")
	closeStore(t, r.store)
	r.store = openStore(t, r.dir)
	r.skills = workruntime.NewSkills(r.store).WithClock(testClock())
	r.start(t, "lead", "retry-a", "retry-ex")
	r.binding.Ref.ExecutionRequestID = "retry-ex"
	r.binding.HostAttemptID = "retry-host"
	r.binding.HostFence = "retry-fence"
	open, err := r.skills.Open(context.Background(), r.binding, ports.WorkParticipantSkillsVersionV1, ports.WorkParticipantSkillsV1())
	if err != nil {
		t.Fatal(err)
	}
	noticed := false
	for _, notice := range open.RecentReceipts {
		if notice.RequestID == "lost-request" && notice.Status == workskillv1.StatusApplied && notice.Effect == workskillv1.EffectCommitted {
			noticed = true
		}
	}
	if !noticed {
		t.Fatalf("committed lost reply is undiscoverable %+v", open)
	}
	recovered := r.call(t, "recover-lost", workskillv1.OperationReceipt, workskillv1.ReceiptArgs{RequestID: "recover-lost", OriginalRequestID: "lost-request"})
	var prior workskillv1.Response
	if err := json.Unmarshal(recovered.Data, &prior); err != nil {
		t.Fatal(err)
	}
	if recovered.Status != workskillv1.StatusApplied || prior.ReceiptID != original.ReceiptID || prior.Effect != workskillv1.EffectCommitted || len(r.load(t).PeerMessages) != 1 {
		t.Fatalf("recovery changed or duplicated the effect: %+v %+v", recovered, prior)
	}
	second := r.call(t, "lost-request", workskillv1.OperationSend, workskillv1.SendArgs{RequestID: "lost-request", To: "bob", Kind: "note", Text: "distinct authorized effect in the new attempt"})
	if second.ReceiptID == original.ReceiptID {
		t.Fatal("independent attempts share a receipt")
	}
	ambiguous := r.call(t, "recover-ambiguous", workskillv1.OperationReceipt, workskillv1.ReceiptArgs{RequestID: "recover-ambiguous", OriginalRequestID: "lost-request"})
	if ambiguous.Status != workskillv1.StatusRefused || ambiguous.Code != "receipt_ambiguous" || ambiguous.Effect != workskillv1.EffectNone || !strings.Contains(string(ambiguous.Data), original.ReceiptID) || !strings.Contains(string(ambiguous.Data), second.ReceiptID) {
		t.Fatalf("request reuse was guessed instead of disambiguated %+v", ambiguous)
	}
	selected := r.call(t, "recover-exact-old", workskillv1.OperationReceipt, workskillv1.ReceiptArgs{RequestID: "recover-exact-old", OriginalRequestID: "lost-request", ReceiptID: original.ReceiptID})
	if selected.Status != workskillv1.StatusApplied || len(r.load(t).PeerMessages) != 2 {
		t.Fatalf("exact old receipt recovery %+v", selected)
	}
}
