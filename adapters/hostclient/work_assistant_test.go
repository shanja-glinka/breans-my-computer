package hostclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

// assistantSigner leaves the test request unsigned; the server under test does not verify it.
type assistantSigner struct{}

func (assistantSigner) Sign(*http.Request, string) error { return nil }

type assistantSeen struct {
	path string
	body []byte
}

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

// assistantRenderAnswer is the ok answer Messenger gives for req.
func assistantRenderAnswer(req workconvv1.AssistantRelayRequest) workconvv1.AssistantRelayResponse {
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

// TestAssistantRelayPostsTheActionToTheHostPathUnchanged: the action goes to the host's own path as it was given, and the answer that
// matches it is returned with its outcome.
func TestAssistantRelayPostsTheActionToTheHostPathUnchanged(t *testing.T) {
	t.Parallel()
	req := assistantRenderRequest(t)
	want, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan assistantSeen, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen <- assistantSeen{path: r.URL.Path, body: body}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(assistantRenderAnswer(req))
	}))
	t.Cleanup(srv.Close)
	out, err := hostclient.New(machinehttp.NewClient(srv.URL, 5*time.Second, assistantSigner{}), "h-1").AssistantRelay(context.Background(), req)
	if err != nil {
		t.Fatalf("relay: %v", err)
	}
	got := <-seen
	if got.path != fmt.Sprintf(workconvv1.HostAssistantActPathFormat, "h-1") || string(got.body) != string(want) {
		t.Fatalf("path %s body %s: the action must reach the host path unchanged", got.path, got.body)
	}
	if out.Outcome != workconvv1.AssistantRelayOK || out.Message == nil || out.Message.TextID != req.TextID {
		t.Fatalf("answer = %+v, want the ok render of the request", out)
	}
}

// TestAssistantRelayRefusesAnAnswerForAnotherAction: an answer that does not match the action is an error, and no outcome leaks out.
func TestAssistantRelayRefusesAnAnswerForAnotherAction(t *testing.T) {
	t.Parallel()
	req := assistantRenderRequest(t)
	other := assistantRenderAnswer(req)
	other.Message.TextID = "text-2"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(other)
	}))
	t.Cleanup(srv.Close)
	out, err := hostclient.New(machinehttp.NewClient(srv.URL, 5*time.Second, assistantSigner{}), "h-1").AssistantRelay(context.Background(), req)
	if !errors.Is(err, workleasev1.ErrInvalid) {
		t.Fatalf("an answer for another text was taken: err %v", err)
	}
	if out.Outcome != "" || out.Message != nil {
		t.Fatalf("the unmatched answer leaked: %+v", out)
	}
}

// TestAssistantRelayKeepsTheWireRefusal: a refused route is the error of the call with its wire code.
func TestAssistantRelayKeepsTheWireRefusal(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(wire.NewError(wire.CodeForbidden, ""))
	}))
	t.Cleanup(srv.Close)
	_, err := hostclient.New(machinehttp.NewClient(srv.URL, 5*time.Second, assistantSigner{}), "h-1").AssistantRelay(context.Background(), assistantRenderRequest(t))
	if wire.CodeOf(err) != wire.CodeForbidden {
		t.Fatalf("refusal = %v, want the forbidden wire code", err)
	}
}
