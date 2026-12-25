package worklocalbroker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// AssistantRelay answers with the fake's error, with its relay, or with the ok answer that matches the request.
func (l *fakeLedger) AssistantRelay(_ context.Context, req workconvv1.AssistantRelayRequest) (workconvv1.AssistantRelayResponse, error) {
	l.calls.Add(1)
	if l.err != nil {
		return workconvv1.AssistantRelayResponse{}, l.err
	}
	if l.relay != nil {
		return l.relay(req)
	}
	return assistantAnswer(req), nil
}

// assistantRenderRequest is a valid render relay of the work core, with a text and an accepted affect.
func assistantRenderRequest(t *testing.T) workconvv1.AssistantRelayRequest {
	t.Helper()
	set := workleasev1.InputSetReceipt{
		ActionKey:        workleasev1.ActionKey{WorkID: "work", ExecutionRequestID: "exec", NativeTurnID: "turn", CallID: "call"},
		InputSetRevision: 1,
		Inputs: []workleasev1.InputOrigin{{
			InputID: "input", SourceKind: workleasev1.OwnerMessage, SourceMessageID: "source", OriginalAuthor: "owner",
			OwnerID: "owner", WorkSeq: 1, RightGeneration: 1,
		}},
	}
	digest, err := set.SetDigest()
	if err != nil {
		t.Fatal(err)
	}
	set.Digest = digest
	act := workconvv1.ActRequest{
		Header:       wire.V1(),
		Scope:        workleasev1.WorkScope{OwnerID: "owner", WorkID: "work", ContainerID: "container", ConversationID: "chat", BindingEpoch: 1, RouteEpoch: 1},
		AgentID:      "agent",
		ItemID:       "item",
		ContextClass: workleasev1.OwnerDialogue,
		MoodEpoch:    1,
		InputSet:     set,
		StartDigest:  "sha256:" + strings.Repeat("a", 64),
		Tool:         "say",
		Arguments:    json.RawMessage("{}"),
	}
	return workconvv1.AssistantRelayRequest{
		Header: wire.V1(), Op: workconvv1.AssistantRelayRender, Act: act,
		Kind: workconvv1.WorkFinal, Text: "Готово", TextID: "text-1",
		Affect: &workconvv1.RenderAffect{Version: "affect/v1", Intensity: 1, Emotion: "neutral"},
	}
}

// assistantAnswer is the ok render answer that Messenger gives for req.
func assistantAnswer(req workconvv1.AssistantRelayRequest) workconvv1.AssistantRelayResponse {
	author := workconvv1.RenderAuthor{ID: "agent", Label: "Агент"}
	m := workconvv1.VisibleWorkMessageV1{
		WorkID: req.Act.Scope.WorkID, ConversationID: req.Act.Scope.ConversationID, ItemID: req.Act.ItemID, InputSet: req.Act.InputSet,
		Author: author, Representative: author, Audience: []string{"owner"}, TextID: req.TextID, Kind: req.Kind,
		Thread: req.Text, Conversation: req.Text, Affect: req.Affect, AttachmentIDs: []string{}, Facts: []workconvv1.RenderFact{},
		Options: []workconvv1.RenderOption{},
	}
	pub := workconvv1.PublicationScope{WorkID: "work", ContainerID: "container", ConversationID: "chat", PublicationEpoch: 1, BindingSnapshotID: "binding-1"}
	return workconvv1.AssistantRelayResponse{Header: wire.V1(), Op: workconvv1.AssistantRelayRender, Outcome: workconvv1.AssistantRelayOK, Message: &m, Publication: &pub}
}

// TestLaneRelaysRenderAndAcceptsItsOwnAnswer: the relay reaches the ledger once and the answer of its request comes back as ok.
func TestLaneRelaysRenderAndAcceptsItsOwnAnswer(t *testing.T) {
	ledger := newFakeLedger()
	client, _, _ := lane(t, ledger, uint32(os.Getuid()))
	req := assistantRenderRequest(t)
	out, err := client.AssistantRelay(context.Background(), req)
	if err != nil {
		t.Fatalf("relay: %v", err)
	}
	if out.Outcome != workconvv1.AssistantRelayOK || out.Message == nil || out.Message.TextID != req.TextID {
		t.Fatalf("relay answer = %+v, want the ok render of the request", out)
	}
	if got := ledger.calls.Load(); got != 1 {
		t.Fatalf("ledger calls = %d, want 1", got)
	}
}

// TestAssistantRelayRefusesAnAnswerForAnotherText: an answer that belongs to another text is never returned as ok.
func TestAssistantRelayRefusesAnAnswerForAnotherText(t *testing.T) {
	ledger := newFakeLedger()
	ledger.relay = func(req workconvv1.AssistantRelayRequest) (workconvv1.AssistantRelayResponse, error) {
		other := req
		other.TextID = "text-2"
		return assistantAnswer(other), nil
	}
	client, _, _ := lane(t, ledger, uint32(os.Getuid()))
	out, err := client.AssistantRelay(context.Background(), assistantRenderRequest(t))
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("relay of a foreign answer: %v, want ErrUnavailable", err)
	}
	if out.Message != nil || out.Outcome != "" {
		t.Fatalf("a foreign answer leaked out: %+v", out)
	}
}

// TestAssistantRelayRefusesAnOkAnswerWithoutItsResult: an ok render without its message is not an answer.
func TestAssistantRelayRefusesAnOkAnswerWithoutItsResult(t *testing.T) {
	ledger := newFakeLedger()
	ledger.relay = func(req workconvv1.AssistantRelayRequest) (workconvv1.AssistantRelayResponse, error) {
		return workconvv1.AssistantRelayResponse{Header: wire.V1(), Op: req.Op, Outcome: workconvv1.AssistantRelayOK}, nil
	}
	client, _, _ := lane(t, ledger, uint32(os.Getuid()))
	if _, err := client.AssistantRelay(context.Background(), assistantRenderRequest(t)); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("relay of an ok answer without its result: %v, want ErrUnavailable", err)
	}
}

// TestAssistantInvalidRequestNeverReachesLedger: a request that fails Validate is refused by the client and by the lane before the ledger.
func TestAssistantInvalidRequestNeverReachesLedger(t *testing.T) {
	ledger := newFakeLedger()
	client, path, secret := lane(t, ledger, uint32(os.Getuid()))

	noText := assistantRenderRequest(t)
	noText.Text = ""
	if _, err := client.AssistantRelay(context.Background(), noText); !errors.Is(err, ErrInvalid) {
		t.Fatalf("relay of an invalid request: %v, want ErrInvalid", err)
	}

	withMessage := assistantRenderRequest(t)
	withMessage.Message = &workconvv1.VisibleWorkMessageV1{}
	unknownOp := assistantRenderRequest(t)
	unknownOp.Op = "bogus"
	for name, req := range map[string]workconvv1.AssistantRelayRequest{"render with a message": withMessage, "unknown operation": unknownOp, "no text": noText} {
		status, code, err := rawPost(path, pathAssistant, bearer(secret), mustJSON(t, req))
		if err != nil {
			t.Fatalf("%s: raw post: %v", name, err)
		}
		if status != 400 || code != codeInvalid {
			t.Fatalf("%s: answer = %d %q, want 400 %q", name, status, code, codeInvalid)
		}
	}
	if got := ledger.calls.Load(); got != 0 {
		t.Fatalf("ledger calls = %d, want 0", got)
	}
}

// TestAssistantRefusalsReachClientAsTheirErrors: each refusal of the ledger or of the neighbour keeps its meaning on the lane, and no
// refusal is returned as an answer.
func TestAssistantRefusalsReachClientAsTheirErrors(t *testing.T) {
	cases := []struct {
		name      string
		ledgerErr error
		outcome   string
		want      error
	}{
		{"forbidden error", ErrForbidden, "", ErrForbidden},
		{"conflict error", ErrConflict, "", ErrConflict},
		{"invalid error", ErrInvalid, "", ErrInvalid},
		{"other error", errors.New("neighbour is down"), "", ErrUnavailable},
		{"forbidden outcome", nil, workconvv1.AssistantRelayForbidden, ErrForbidden},
		{"conflict outcome", nil, workconvv1.AssistantRelayConflict, ErrConflict},
		{"invalid outcome", nil, workconvv1.AssistantRelayInvalid, ErrInvalid},
		{"unavailable outcome", nil, workconvv1.AssistantRelayUnavailable, ErrUnavailable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ledger := newFakeLedger()
			ledger.relay = func(req workconvv1.AssistantRelayRequest) (workconvv1.AssistantRelayResponse, error) {
				if c.outcome == "" {
					return workconvv1.AssistantRelayResponse{}, c.ledgerErr
				}
				return workconvv1.AssistantRelayResponse{Header: wire.V1(), Op: req.Op, Outcome: c.outcome}, nil
			}
			client, _, _ := lane(t, ledger, uint32(os.Getuid()))
			out, err := client.AssistantRelay(context.Background(), assistantRenderRequest(t))
			if !errors.Is(err, c.want) {
				t.Fatalf("relay: %v, want %v", err, c.want)
			}
			if out.Outcome != "" || out.Message != nil {
				t.Fatalf("a refusal returned an answer: %+v", out)
			}
		})
	}
}
