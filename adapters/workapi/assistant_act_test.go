package workapi

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

type fakeAssistantActs struct {
	receipt workconvv1.ActReceipt
	err     error
}

func (f *fakeAssistantActs) ExecuteCall(context.Context, workconvv1.ActCall) (workconvv1.ActReceipt, error) {
	return f.receipt, f.err
}

// testAssistantActCall is the compact form of an action: the host names the call and its tool, never the input set.
func testAssistantActCall(act workconvv1.ActRequest) workconvv1.ActCall {
	return workconvv1.ActCall{
		Header: wire.V1(), ExecutionRequestID: act.InputSet.ActionKey.ExecutionRequestID, NativeTurnID: act.InputSet.ActionKey.NativeTurnID,
		CallID: act.InputSet.ActionKey.CallID, Tool: act.Tool, Arguments: act.Arguments, ActionVersion: act.ActionVersion,
	}
}

func testAssistantActRequest(t *testing.T) workconvv1.ActRequest {
	t.Helper()
	scope := workleasev1.WorkScope{OwnerID: "owner", WorkID: "work-1", ContainerID: "container-1", ConversationID: "conv-1", BindingEpoch: 1, RouteEpoch: 1}
	set := workleasev1.InputSetReceipt{
		ActionKey:        workleasev1.ActionKey{WorkID: "work-1", ExecutionRequestID: "exec-1", NativeTurnID: "native-1", CallID: "call-1"},
		InputSetRevision: 1,
		Inputs: []workleasev1.InputOrigin{{
			InputID: "input-1", SourceKind: workleasev1.OwnerMessage, SourceMessageID: "source-1",
			OriginalAuthor: "owner", OwnerID: "owner", WorkSeq: 1, RightGeneration: 1,
		}},
	}
	digest, err := set.SetDigest()
	if err != nil {
		t.Fatal(err)
	}
	set.Digest = digest
	return workconvv1.ActRequest{
		Header: wire.V1(), Scope: scope, AgentID: "agent-1", ItemID: "item-1", ContextClass: workleasev1.OwnerDialogue,
		InputSet: set, StartDigest: workleasev1.Digest([]byte("start")), Tool: "silent", Arguments: json.RawMessage(`{}`),
		ActionVersion: workconvv1.AssistantActionVersion,
	}
}

func testAssistantActReceipt(t *testing.T, act workconvv1.ActRequest) workconvv1.ActReceipt {
	t.Helper()
	digest, err := workleasev1.DigestOf(act)
	if err != nil {
		t.Fatal(err)
	}
	return workconvv1.ActReceipt{
		Header: wire.V1(), ActionKey: act.InputSet.ActionKey, InputSetRevision: act.InputSet.InputSetRevision,
		InputSetDigest: act.InputSet.Digest, RequestDigest: digest, Outcome: "applied", ActionVersion: act.ActionVersion,
	}
}

// assistantActCall answers one envelope of the action callback and decodes the reply.
func assistantActCall(t *testing.T, acts AssistantActs, envelope any) (assistantActReply, bool) {
	t.Helper()
	body, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	raw, ok := assistantActAnswer(context.Background(), body, acts)
	if !ok {
		return assistantActReply{}, false
	}
	var reply assistantActReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	return reply, true
}

func TestAssistantActAnswerIgnoresOtherOperations(t *testing.T) {
	s := &fakeAssistantActs{}
	if _, ok := assistantActCall(t, s, map[string]any{"v": workv1.Version, "op": OpParticipantCall}); ok {
		t.Fatal("another operation was answered by the action callback")
	}
}

func TestAssistantActAnswerReturnsReceiptOfExactAction(t *testing.T) {
	act := testAssistantActRequest(t)
	call := testAssistantActCall(act)
	s := &fakeAssistantActs{receipt: testAssistantActReceipt(t, act)}
	reply, ok := assistantActCall(t, s, assistantActRequest{V: workv1.Version, Op: OpAssistantAct, Act: call})
	if !ok || reply.Error != nil || reply.Receipt == nil || !reply.Receipt.MatchesCall(call) {
		t.Fatalf("exact receipt not returned: %+v", reply)
	}
}

func TestAssistantActAnswerRefusesReceiptOfAnotherAction(t *testing.T) {
	act := testAssistantActRequest(t)
	call := testAssistantActCall(act)
	other := testAssistantActReceipt(t, act)
	other.ActionKey.CallID = "call-other"
	s := &fakeAssistantActs{receipt: other}
	reply, ok := assistantActCall(t, s, assistantActRequest{V: workv1.Version, Op: OpAssistantAct, Act: call})
	if !ok || reply.Receipt != nil || reply.Error == nil {
		t.Fatalf("receipt of another action was returned: %+v", reply)
	}
}

func TestAssistantActAnswerMapsRefusals(t *testing.T) {
	call := testAssistantActCall(testAssistantActRequest(t))
	cases := []struct {
		name string
		err  error
		code string
	}{
		{"not live", workruntime.ErrAssistantAttemptNotLive, workv1.CodeNotFound},
		{"does not fit", workleasev1.ErrInvalid, workv1.CodeInvalidRequest},
	}
	for _, c := range cases {
		s := &fakeAssistantActs{err: c.err}
		reply, ok := assistantActCall(t, s, assistantActRequest{V: workv1.Version, Op: OpAssistantAct, Act: call})
		if !ok || reply.Error == nil || reply.Error.Code != c.code {
			t.Fatalf("%s: code %+v", c.name, reply.Error)
		}
	}
	unknown := &fakeAssistantActs{err: errors.New("store down")}
	reply, _ := assistantActCall(t, unknown, assistantActRequest{V: workv1.Version, Op: OpAssistantAct, Act: call})
	if reply.Error == nil || reply.Error.Code != workv1.CodeInternal || reply.Error.Message == "store down" {
		t.Fatalf("internal failure leaked its text: %+v", reply.Error)
	}
}

func TestAssistantActAnswerRefusesUnboundCallers(t *testing.T) {
	call := testAssistantActCall(testAssistantActRequest(t))
	var unavailable AssistantActs
	reply, _ := assistantActCall(t, unavailable, assistantActRequest{V: workv1.Version, Op: OpAssistantAct, Act: call})
	if reply.Error == nil || reply.Error.Code != workv1.CodeUnknownOp {
		t.Fatalf("action without a use case: %+v", reply.Error)
	}
	s := &fakeAssistantActs{}
	raw, ok := assistantActAnswer(context.Background(), []byte(`{"v":1,"op":"assistant_act","act":{},"extra":true}`), s)
	if !ok || len(raw) == 0 {
		t.Fatal("a malformed action was not answered")
	}
	var reply2 assistantActReply
	if err := json.Unmarshal(raw, &reply2); err != nil || reply2.Error == nil || reply2.Error.Code != workv1.CodeInvalidRequest {
		t.Fatalf("malformed action not refused as invalid: %+v %v", reply2.Error, err)
	}
}
