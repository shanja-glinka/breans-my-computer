package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// telegramGateStore serves the state of a Work and the open native session of one binding to the gate of a Telegram write.
type telegramGateStore struct {
	telegramWriteStore
	binding workskillv1.Binding
	closed  bool
	// calls counts ApplySkillCall, which takes a call of the attempt's allowance; reads counts ReadSkillSession, which takes none.
	calls, reads int
}

func (s *telegramGateStore) ApplySkillCall(_ context.Context, _, _, _, _ string, fn workstate.SkillTransition) (workstate.Receipt, work.State, json.RawMessage, error) {
	s.calls++
	data, err := encodeSkillMetadata(skillMetadata{Native: true, Binding: s.binding, Closed: s.closed})
	if err != nil {
		return workstate.Receipt{}, work.State{}, nil, err
	}
	_, _, _, _, raw, err := fn(s.state, workstate.SkillSession{Data: data})
	return workstate.Receipt{}, s.state, raw, err
}

// ReadSkillSession serves the same session without a call; the probe counts the reads, so a test sees that it used no ApplySkillCall.
func (s *telegramGateStore) ReadSkillSession(context.Context, string, string) (work.State, workstate.SkillSession, error) {
	data, err := encodeSkillMetadata(skillMetadata{Native: true, Binding: s.binding, Closed: s.closed})
	if err != nil {
		return work.State{}, workstate.SkillSession{}, err
	}
	s.reads++
	return s.state, workstate.SkillSession{Data: data}, nil
}

func (s *telegramGateStore) ApplySkillCompletion(context.Context, string, string, string, string, workstate.SkillTransition) (workstate.Receipt, work.State, error) {
	return workstate.Receipt{}, work.State{}, errors.New("not used")
}

// Apply keeps the transition of a command on the state of the Work, as the store does: a refused transition returns its error.
func (s *telegramGateStore) Apply(_ context.Context, _, _, _ string, fn workstate.Transition) (workstate.Receipt, work.State, error) {
	next, _, _, err := fn(s.state)
	if err != nil {
		return workstate.Receipt{}, s.state, err
	}
	s.state = next
	return workstate.Receipt{Applied: true}, next, nil
}

func telegramGateBinding() workskillv1.Binding {
	return workskillv1.Binding{Ref: workskillv1.AttemptRef{WorkID: "work", ExecutionRequestID: "ex-1"}, HostAttemptID: "attempt-1", HostFence: "1", HostGeneration: 1}
}

type telegramGateRig struct {
	uc    *RoleToolCalls
	tools *memTools
	clock *stepClock
	store *telegramGateStore
}

func newTelegramGateRig(t *testing.T) telegramGateRig {
	t.Helper()
	state := telegramWriteState()
	state.Work.ConfigRevision = "rev"
	state.Items[0].State, state.Items[0].AssigneeID = work.ItemRunning, "agent"
	state.Attempts = []work.Attempt{{
		ExecutionRequestID: "ex-1", ItemID: "assignment", ParticipantID: "agent", Outcome: work.OutcomeOpen,
		Snapshot: work.Snapshot{Role: "assistant", ConfigRevision: "rev", Schema: true},
	}}
	store := &telegramGateStore{telegramWriteStore: telegramWriteStore{state: state}, binding: telegramGateBinding()} //nolint:modernize // the embedded store is the one the rig reads back
	tools, clock := newMemTools(), &stepClock{now: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	uc := &RoleToolCalls{store: store, tools: tools, clock: clock, audience: telegramWriteAudience{personal: true}}
	return telegramGateRig{uc: uc, tools: tools, clock: clock, store: store}
}

func telegramSend(key string) TelegramAuthorizeCall {
	return TelegramAuthorizeCall{Tool: "telegram_send", ActionKey: key, Peer: "@andrea", Summary: "send to @andrea: Привет"}
}

func wantTelegramRefusal(t *testing.T, err error, code string) {
	t.Helper()
	refusal, ok := errors.AsType[*TelegramRefusal](err)
	if !ok || refusal.Code != code {
		t.Fatalf("want the refusal %s, got %v", code, err)
	}
}

// The grant of a write is the journal key of its action key, its random id is the shared derivation, and the grant is journaled once.
func TestTelegramAuthorizeGrantsTheJournalKeyAndRecordsItOnce(t *testing.T) {
	rig := newTelegramGateRig(t)
	first, err := rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), telegramSend("attempt-1:telegram_send:aa"))
	if err != nil {
		t.Fatal(err)
	}
	if want := telegramJournalKey("work", "assignment", "attempt-1:telegram_send:aa"); first.GrantID != want || first.RandomID != loopv1.TelegramRandomID(want) || first.RandomID <= 0 {
		t.Fatalf("grant %+v", first)
	}
	// The action has a grant and no receipt yet: a repeat is not given the grant again, because the first run may be running or cut off.
	_, err = rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), telegramSend("attempt-1:telegram_send:aa"))
	wantTelegramRefusal(t, err, TelegramCodeOutcomeUnknown)
	if len(rig.tools.calls) != 1 || rig.tools.calls[0].Outcome != telegramOutcomeAuthorized || rig.tools.calls[0].Digest != first.GrantID || rig.tools.calls[0].ToolName != "telegram_send" {
		t.Fatalf("journal %+v", rig.tools.calls)
	}
}

// A repeat of an action the journal holds is never run again: it meets the outcome recorded for it (IMPL-084 R1-A09). An edit, a reaction, a read
// mark and a delete carry no random id, so the authority is the one that closes the repeat.
func TestTelegramAuthorizeClosesARepeatOfAnActionWithAnOutcome(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tool     string
		report   TelegramReportCall
		wantCode string
		wantText string
	}{
		{name: "confirmed", tool: "telegram_edit", report: TelegramReportCall{Status: TelegramStatusConfirmed, MessageIDs: []int{7, 8}}, wantCode: TelegramCodeAlreadyDone, wantText: "7,8"},
		{name: "refused by Telegram", tool: "telegram_delete", report: TelegramReportCall{Status: TelegramStatusFailed, Code: "forbidden"}, wantCode: TelegramCodeAlreadyDone, wantText: "changed nothing"},
		{name: "unknown", tool: "telegram_react", report: TelegramReportCall{Status: TelegramStatusUnknown}, wantCode: TelegramCodeOutcomeUnknown, wantText: "Never send it again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTelegramGateRig(t)
			call := TelegramAuthorizeCall{Tool: tc.tool, ActionKey: "attempt-1:" + tc.tool + ":bb", Peer: "@andrea", Summary: "change a message in @andrea"}
			grant, err := rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), call)
			if err != nil {
				t.Fatal(err)
			}
			tc.report.GrantID = grant.GrantID
			if err := rig.uc.TelegramReport(t.Context(), telegramGateBinding(), tc.report); err != nil {
				t.Fatal(err)
			}
			journaled := len(rig.tools.calls)
			_, err = rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), call)
			wantTelegramRefusal(t, err, tc.wantCode)
			if refusal, _ := errors.AsType[*TelegramRefusal](err); !strings.Contains(refusal.Message, tc.wantText) {
				t.Fatalf("the refusal %q does not say %q", refusal.Message, tc.wantText)
			}
			if len(rig.tools.calls) != journaled {
				t.Fatalf("a closed repeat was journaled again: %+v", rig.tools.calls)
			}
			// Another action of the same tool is another write and is admitted.
			other := call
			other.ActionKey = "attempt-1:" + tc.tool + ":cc"
			if _, err := rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), other); err != nil {
				t.Fatalf("another action was refused: %v", err)
			}
		})
	}
}

// The probe the host sends before it offers the Telegram tools to an attempt admits the owner's own assignment in the owner's private Work, records
// nothing, and refuses any other attempt (IMPL-084 R1-A13).
func TestTelegramReadScopeAdmitsOnlyTheOwnersOwnAssignment(t *testing.T) {
	rig := newTelegramGateRig(t)
	probe := TelegramAuthorizeCall{Tool: loopv1.ToolTelegramReadScope, ActionKey: "read-scope:attempt-1", Peer: "telegram", Summary: "offer the Telegram tools to this attempt"}
	grant, err := rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), probe)
	if err != nil || grant.GrantID == "" || grant.RandomID < 1 {
		t.Fatalf("the owner's own assignment was not admitted: %+v %v", grant, err)
	}
	if len(rig.tools.calls) != 0 {
		t.Fatalf("a probe was journaled: %+v", rig.tools.calls)
	}
	// The probe takes no call of the attempt's allowance (IMPL-084 phase 7 R2-06).
	if rig.store.calls != 0 || rig.store.reads != 1 {
		t.Fatalf("the probe used %d skill calls and %d reads, want 0 and 1", rig.store.calls, rig.store.reads)
	}
	rig.uc.audience = telegramWriteAudience{personal: false}
	_, err = rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), probe)
	wantTelegramRefusal(t, err, TelegramCodeNeedsOwnerRequest)
	rig.uc.audience = telegramWriteAudience{personal: true}
	rig.store.closed = true
	_, err = rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), probe)
	wantTelegramRefusal(t, err, TelegramCodeUnavailable)
}

// Marking a chat read changes what the owner sees, so it is a write tool with a grant of its own (IMPL-084 R1-A10).
func TestTelegramMarkReadIsAdmittedAsAWrite(t *testing.T) {
	rig := newTelegramGateRig(t)
	call := TelegramAuthorizeCall{Tool: "telegram_mark_read", ActionKey: "attempt-1:telegram_mark_read:dd", Peer: "@andrea", Summary: "mark @andrea read up to message 9"}
	if _, err := rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), call); err != nil {
		t.Fatalf("a read mark was not admitted as a write: %v", err)
	}
}

// A write that does not serve the owner's assignment, or whose attempt is not the open one, is refused with a code and is not journaled.
func TestTelegramAuthorizeRefusesWithoutAuthorityOrAnOpenAttempt(t *testing.T) {
	rig := newTelegramGateRig(t)
	rig.uc.audience = telegramWriteAudience{personal: false}
	_, err := rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), telegramSend("k-1"))
	wantTelegramRefusal(t, err, TelegramCodeNeedsOwnerRequest)

	rig.uc.audience = telegramWriteAudience{personal: true}
	rig.store.closed = true
	_, err = rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), telegramSend("k-1"))
	wantTelegramRefusal(t, err, TelegramCodeUnavailable)

	rig.store.closed = false
	other := telegramGateBinding()
	other.Ref.ExecutionRequestID = "ex-2"
	rig.store.binding = telegramGateBinding()
	_, err = rig.uc.TelegramAuthorize(t.Context(), other, telegramSend("k-1"))
	wantTelegramRefusal(t, err, TelegramCodeUnavailable)

	bad := telegramSend("k-1")
	bad.Tool = "telegram_history"
	_, err = rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), bad)
	wantTelegramRefusal(t, err, TelegramCodeUnavailable)
	if len(rig.tools.calls) != 0 {
		t.Fatalf("a refused write was journaled: %+v", rig.tools.calls)
	}
}

// A second write waits for the receipt of the first: it is held for ten minutes, and goes through once the first has its receipt.
func TestTelegramAuthorizeHoldsASecondWriteUntilTheFirstHasItsReceipt(t *testing.T) {
	rig := newTelegramGateRig(t)
	first, err := rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), telegramSend("k-1"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), telegramSend("k-2"))
	wantTelegramRefusal(t, err, TelegramCodeHeld)
	if err := rig.uc.TelegramReport(t.Context(), telegramGateBinding(), TelegramReportCall{GrantID: first.GrantID, Status: TelegramStatusConfirmed, MessageIDs: []int{7}}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), telegramSend("k-2")); err != nil {
		t.Fatalf("the second write stayed held after the receipt: %v", err)
	}
	// The second grant has no receipt either; after ten minutes it no longer holds the third.
	if _, err := rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), telegramSend("k-3")); err == nil {
		t.Fatal("a third write ran while the second had no receipt")
	}
	rig.clock.now = rig.clock.now.Add(11 * time.Minute)
	if _, err := rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), telegramSend("k-3")); err != nil {
		t.Fatalf("a grant without receipt held its Work for ever: %v", err)
	}
}

// The report records the outcome with the message ids, accepts a later outcome for the same grant, ignores a repeat, needs no open attempt,
// and refuses a grant the work core never gave.
func TestTelegramReportRecordsTheOutcomeOfAGrant(t *testing.T) {
	rig := newTelegramGateRig(t)
	grant, err := rig.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), telegramSend("k-1"))
	if err != nil {
		t.Fatal(err)
	}
	rig.store.closed = true // the turn is over: the report does not need the open attempt
	report := TelegramReportCall{GrantID: grant.GrantID, Status: TelegramStatusUnknown}
	for range 2 {
		if err := rig.uc.TelegramReport(t.Context(), telegramGateBinding(), report); err != nil {
			t.Fatal(err)
		}
	}
	if len(rig.tools.calls) != 2 || rig.tools.calls[1].Outcome != telegramOutcomeUnknown {
		t.Fatalf("journal after a repeated unknown: %+v", rig.tools.calls)
	}
	report = TelegramReportCall{GrantID: grant.GrantID, Status: TelegramStatusConfirmed, MessageIDs: []int{7, 8}}
	if err := rig.uc.TelegramReport(t.Context(), telegramGateBinding(), report); err != nil {
		t.Fatal(err)
	}
	if last := rig.tools.calls[len(rig.tools.calls)-1]; last.Outcome != "telegram_confirmed:7,8" || last.Digest != grant.GrantID || last.RoleKey != "assistant" {
		t.Fatalf("last record %+v", last)
	}
	other := telegramGateBinding()
	other.Ref.ExecutionRequestID = "ex-2"
	wantTelegramRefusal(t, rig.uc.TelegramReport(t.Context(), other, report), TelegramCodeUnknownGrant)
	wantTelegramRefusal(t, rig.uc.TelegramReport(t.Context(), telegramGateBinding(), TelegramReportCall{GrantID: "work-nope", Status: TelegramStatusConfirmed}), TelegramCodeUnknownGrant)
	wantTelegramRefusal(t, rig.uc.TelegramReport(t.Context(), telegramGateBinding(), TelegramReportCall{GrantID: grant.GrantID, Status: "maybe"}), TelegramCodeUnavailable)
}
