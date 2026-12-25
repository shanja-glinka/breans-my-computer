package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// testCall is the compact form of an action of the fixture attempt, as the host forwards it.
func testCall(start workleasev1.StartRequest, tool, call, args string, preview *workconvv1.PreviewReceipt) workconvv1.ActCall {
	return workconvv1.ActCall{
		Header: wire.V1(), ExecutionRequestID: start.ExecutionRequestID, NativeTurnID: "native-1", CallID: call,
		Tool: tool, Arguments: json.RawMessage(args), Preview: preview, ActionVersion: workconvv1.AssistantActionVersion,
	}
}

func TestAssistantActCallPreviewThenSayCommitsOneCandidateWithThePreviewIdentity(t *testing.T) {
	start := testStart()
	journal := &fakeActJournal{}
	uc := newTestAct(t, &fakeActAttempts{start: start}, journal, &fakeActPreview{})
	pv, err := uc.ExecuteCall(t.Context(), testCall(start, "preview", "call-1", `{"kind":"say","text":"hello","emotion":"warm","intensity":1}`, nil))
	if err != nil || pv.Outcome != "applied" || pv.Preview == nil || len(journal.actions) != 0 {
		t.Fatalf("preview: %+v %v writes=%d", pv, err, len(journal.actions))
	}
	say, err := uc.ExecuteCall(t.Context(), testCall(start, "say", "call-2", `{"text":"hello","emotion":"warm","intensity":1}`, pv.Preview))
	if err != nil || say.Outcome != "applied" || say.ActionKey.CallID != "call-2" {
		t.Fatalf("say: %+v %v", say, err)
	}
	if len(journal.candidates) != 1 || journal.candidates[0] == nil {
		t.Fatalf("want one candidate from the say, got %d", len(journal.candidates))
	}
	if got := journal.candidates[0].Payload.InputSet.ActionKey.CallID; got != "call-1" {
		t.Fatalf("the visible message must carry the input set of the previewing call, got call %q", got)
	}
}

func TestAssistantActCallOfAnotherTurnOrUnknownAttemptIsNotLive(t *testing.T) {
	start := testStart()
	journal := &fakeActJournal{}
	uc := newTestAct(t, &fakeActAttempts{start: start}, journal, &fakeActPreview{})
	otherTurn := testCall(start, "silent", "call-1", `{}`, nil)
	otherTurn.NativeTurnID = "native-2"
	unknown := testCall(start, "silent", "call-1", `{}`, nil)
	unknown.ExecutionRequestID = "exec-9"
	for name, call := range map[string]workconvv1.ActCall{"another native turn": otherTurn, "unknown attempt": unknown} {
		if _, err := uc.ExecuteCall(t.Context(), call); !errors.Is(err, ErrAssistantAttemptNotLive) {
			t.Fatalf("%s: got %v, want not live", name, err)
		}
	}
	if len(journal.actions) != 0 {
		t.Fatalf("refused calls wrote %d actions", len(journal.actions))
	}
}

// TestAssistantActCallBeforeTheLaneObservedTheTurnAsksTheHostFirst: a call that races the lane's status pass makes the work core ask the
// host for the attested turn before it completes the call; without a refresh, or when the host still attests none, it is not live.
func TestAssistantActCallBeforeTheLaneObservedTheTurnAsksTheHostFirst(t *testing.T) {
	start := testStart()
	attempts := &fakeActAttempts{start: start, unobserved: true}
	journal := &fakeActJournal{}
	if _, err := newTestAct(t, attempts, journal, &fakeActPreview{}).ExecuteCall(t.Context(), testCall(start, "silent", "call-1", `{}`, nil)); !errors.Is(err, ErrAssistantAttemptNotLive) {
		t.Fatalf("without a refresh: %v, want not live", err)
	}
	asked := 0
	uc := newTestAct(t, attempts, journal, &fakeActPreview{}).WithNativeTurnRefresh(func(_ context.Context, id string) error {
		asked++
		if id == start.ExecutionRequestID {
			attempts.unobserved = false
		}
		return nil
	})
	receipt, err := uc.ExecuteCall(t.Context(), testCall(start, "silent", "call-1", `{}`, nil))
	if err != nil || asked != 1 || receipt.ActionKey.NativeTurnID != "native-1" {
		t.Fatalf("after the refresh: %+v %v asked=%d", receipt, err, asked)
	}
	if _, err := uc.ExecuteCall(t.Context(), testCall(start, "silent", "call-2", `{}`, nil)); err != nil || asked != 1 {
		t.Fatalf("an observed turn asks again: %v asked=%d", err, asked)
	}
}

func TestAssistantActRefusesToolOutsideTheFrozenManifest(t *testing.T) {
	for name, manifest := range map[string]*workleasev1.ManifestV1{
		"without the tool":   {ToolNames: []string{"preview", "say"}},
		"without a manifest": nil,
	} {
		start := testStart()
		start.Manifest = manifest
		journal := &fakeActJournal{}
		uc := newTestAct(t, &fakeActAttempts{start: start}, journal, &fakeActPreview{})
		if _, err := uc.ExecuteCall(t.Context(), testCall(start, "silent", "call-1", `{}`, nil)); !errors.Is(err, workleasev1.ErrInvalid) {
			t.Fatalf("%s: got %v, want invalid", name, err)
		}
		if len(journal.actions) != 0 {
			t.Fatalf("%s: a refused tool wrote %d actions", name, len(journal.actions))
		}
	}
}

func TestAssistantActSayWithPreviewOfAnotherAttemptIsDeniedWithoutWrite(t *testing.T) {
	start := testStart()
	journal := &fakeActJournal{}
	uc := newTestAct(t, &fakeActAttempts{start: start}, journal, &fakeActPreview{})
	pv := previewFor(t, uc, start, "say", `{"kind":"say","text":"hello","emotion":"warm","intensity":1}`)
	foreign := *pv.Preview
	foreign.ActionKey.ExecutionRequestID = "exec-2"
	receipt, err := uc.Execute(t.Context(), testAction(t, start, "say", "call-2", `{"text":"hello","emotion":"warm","intensity":1}`, &foreign))
	if err != nil || receipt.Outcome != "preview_mismatch" {
		t.Fatalf("foreign preview: %+v %v", receipt, err)
	}
	if len(journal.actions) != 0 {
		t.Fatalf("a foreign preview wrote %d actions", len(journal.actions))
	}
}
