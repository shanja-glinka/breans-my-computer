package workapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

type participantToolReceiptFixture workskillv1.ToolResponse

func (f participantToolReceiptFixture) Call(context.Context, workskillv1.Binding, workskillv1.ToolCall) (workskillv1.ToolResponse, error) {
	return workskillv1.ToolResponse(f), nil
}

func TestParticipantToolSocketCarriesCommittedPrivateWorkEffects(t *testing.T) {
	data := workskillv1.ToolOutcome{ExitCode: 0, Output: `{"path":"/turn/selection.png","name":"selection.png"}`}.Encode()
	fixture := participantToolReceiptFixture{Status: workskillv1.StatusApplied, Effect: workskillv1.EffectCommitted, Data: data}
	deps := nopDeps()
	deps.ParticipantTools = fixture
	client := NewClient(startServer(t, deps), time.Second)
	binding := workskillv1.Binding{Ref: workskillv1.AttemptRef{WorkID: "work", ExecutionRequestID: "execution"}, HostAttemptID: "host-attempt", HostFence: "fence", HostGeneration: 7}
	got, err := client.ParticipantTool(t.Context(), binding, workskillv1.ToolCall{Name: "desktop_share_selection"})
	if err != nil || got.Status != fixture.Status || got.Effect != fixture.Effect || string(got.Data) != string(data) || got.Image != nil {
		t.Fatalf("committed tool receipt: %+v, %v", got, err)
	}
	fixture.Status = workskillv1.StatusRefused
	if err := validateToolResponse(workskillv1.ToolResponse(fixture)); !errors.Is(err, errBadParticipantAnswer) {
		t.Fatalf("a refused tool claimed a committed effect: %v", err)
	}
}

type nativeImageTransportFixture func(workskillv1.Binding, workskillv1.ToolCall) (workskillv1.ToolResponse, error)

func (f nativeImageTransportFixture) Call(_ context.Context, b workskillv1.Binding, c workskillv1.ToolCall) (workskillv1.ToolResponse, error) {
	return f(b, c)
}

func TestNativeWorkImageCompletionHasABoundedDedicatedSocketEnvelope(t *testing.T) {
	binding := workskillv1.Binding{Ref: workskillv1.AttemptRef{WorkID: "work", ExecutionRequestID: "execution"}, HostAttemptID: "attempt", HostFence: "fence", HostGeneration: 7}
	payload := bytes.Repeat([]byte{0xae}, MaxRequestBytes+1)
	deps := nopDeps()
	deps.ParticipantTools = nativeImageTransportFixture(func(b workskillv1.Binding, c workskillv1.ToolCall) (workskillv1.ToolResponse, error) {
		if b != binding || c.NativeImageStage != workskillv1.NativeImageComplete || !bytes.Equal(c.GeneratedImage, payload) {
			return workskillv1.ToolResponse{}, errInvalidPayload
		}
		return workskillv1.ToolResponse{Status: workskillv1.StatusApplied, Effect: workskillv1.EffectNone}, nil
	})
	client := NewClient(startServer(t, deps), time.Second)
	call := workskillv1.ToolCall{Name: workskillv1.GenerateImageTool, NativeImageStage: workskillv1.NativeImageComplete, GeneratedImage: payload}
	if got, err := client.ParticipantTool(t.Context(), binding, call); err != nil || got.Status != workskillv1.StatusApplied {
		t.Fatalf("the native completion lost the bound provider bytes: %+v %v", got, err)
	}
	call.NativeImageStage = workskillv1.NativeImageReserve
	body, err := json.Marshal(participantToolRequest{V: workskillv1.Version, Op: OpParticipantTool, Binding: binding, Tool: call})
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.exchange(t.Context(), body)
	var refusal workv1.Response
	if err != nil || json.Unmarshal(response, &refusal) != nil || refusal.Error == nil || refusal.Error.Code != workv1.CodeRequestTooLarge {
		t.Fatalf("a non-completion bypassed the ordinary request bound: %s %v", response, err)
	}
}

type participantFixture struct {
	mu                                sync.Mutex
	opened, called, closed, unstarted int
	binding                           workskillv1.Binding
}

func (f *participantFixture) Open(_ context.Context, b workskillv1.Binding, catalog string, names []string) (workskillv1.OpenResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened++
	f.binding = b
	return workskillv1.OpenResult{CatalogVersion: catalog, SkillNames: names}, nil
}

func (f *participantFixture) Call(_ context.Context, b workskillv1.Binding, c workskillv1.Call) (workskillv1.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.called++
	f.binding = b
	return workskillv1.Response{RequestID: c.RequestID, ReceiptID: "stable-receipt", Status: workskillv1.StatusRefused, Effect: workskillv1.EffectNone, Code: "not_found", Field: "item_id", TargetID: "unknown#+東京", Recovery: []string{"work_list"}}, nil
}

func (f *participantFixture) Close(_ context.Context, b workskillv1.Binding) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed++
	f.binding = b
	return nil
}

func (f *participantFixture) CloseUnstarted(_ context.Context, b workskillv1.Binding) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unstarted++
	f.binding = b
	return nil
}

func TestParticipantPrivateSocketCarriesBindingAndTypedReceipts(t *testing.T) {
	fixture := &participantFixture{}
	deps := nopDeps()
	deps.ParticipantSkills = fixture
	client := NewClient(startServer(t, deps), time.Second)
	binding := workskillv1.Binding{Ref: workskillv1.AttemptRef{WorkID: "work#+東京", ExecutionRequestID: "execution#+東京"}, HostAttemptID: "host-attempt", HostFence: "fence", HostGeneration: 7}
	open, err := client.OpenParticipant(context.Background(), binding, "catalog", []string{"work_read"})
	if err != nil || open.CatalogVersion != "catalog" {
		t.Fatalf("open %+v %v", open, err)
	}
	response, err := client.ParticipantCall(context.Background(), binding, workskillv1.Call{RequestID: "request#+東京", Operation: workskillv1.OperationRead, Args: json.RawMessage(`{"request_id":"request#+東京","operation":"read_source","source_id":"unknown#+東京"}`)})
	if err != nil || response.Code != "not_found" || response.TargetID != "unknown#+東京" || response.ReceiptID != "stable-receipt" || response.Effect != workskillv1.EffectNone {
		t.Fatalf("typed rejection %+v %v", response, err)
	}
	if err := client.CloseParticipantUnstarted(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	if err := client.CloseParticipant(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.binding != binding || fixture.opened != 1 || fixture.called != 1 || fixture.unstarted != 1 || fixture.closed != 1 {
		t.Fatalf("binding or disposition changed: %+v", fixture)
	}
}

func TestParticipantEnvelopeCannotSmuggleOwnerActorOrCloseDisposition(t *testing.T) {
	fixture := &participantFixture{}
	deps := nopDeps()
	deps.ParticipantSkills = fixture
	client := NewClient(startServer(t, deps), time.Second)
	// Neither the generic owner envelope nor an extra top-level field fits the dedicated host protocol.
	for _, body := range []string{`{"v":1,"op":"participant_call","work_id":"work","actor":"owner","payload":{}}`, `{"v":1,"op":"participant_close","binding":{"ref":{"work_id":"w","execution_request_id":"e"},"host_attempt_id":"h","host_fence":"f","host_generation":1},"disposition":"succeeded"}`} {
		raw, err := client.exchange(context.Background(), []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		var reply participantCallReply
		if err := json.Unmarshal(raw, &reply); err != nil {
			t.Fatal(err)
		}
		if reply.Error == nil {
			t.Fatalf("invalid private envelope accepted: %s", raw)
		}
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.called != 0 || fixture.closed != 0 || fixture.unstarted != 0 {
		t.Fatal("invalid envelope reached a use case")
	}
}
