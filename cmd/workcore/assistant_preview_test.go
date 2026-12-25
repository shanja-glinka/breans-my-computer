package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worklocalbroker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// fakeRelay answers the relay with fixed values and keeps the last request it was given.
type fakeRelay struct {
	got  workconvv1.AssistantRelayRequest
	resp workconvv1.AssistantRelayResponse
	err  error
}

func (f *fakeRelay) AssistantRelay(_ context.Context, req workconvv1.AssistantRelayRequest) (workconvv1.AssistantRelayResponse, error) {
	f.got = req
	return f.resp, f.err
}

// previewAct is the action of a visible say; the fake relay does not validate it.
func previewAct() workconvv1.ActRequest {
	return workconvv1.ActRequest{Header: wire.V1(), Tool: "say"}
}

// TestRelayPreviewRenderSendsTheRenderFactsAndReturnsTheMessage: the render names the facts of the reply and returns the message with
// its publication.
func TestRelayPreviewRenderSendsTheRenderFactsAndReturnsTheMessage(t *testing.T) {
	msg := workconvv1.VisibleWorkMessageV1{TextID: "text-1"}
	pub := workconvv1.PublicationScope{WorkID: "work-1"}
	rel := &fakeRelay{resp: workconvv1.AssistantRelayResponse{
		Header: wire.V1(), Op: workconvv1.AssistantRelayRender, Outcome: workconvv1.AssistantRelayOK, Message: &msg, Publication: &pub,
	}}
	affect := &workconvv1.RenderAffect{Version: "affect/v1", Intensity: 1, Emotion: "neutral"}
	out, err := relayPreview{client: rel}.Render(context.Background(), previewAct(), workconvv1.WorkFinal, "Готово", affect, "text-1", "")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if out.Message.TextID != "text-1" || out.Publication.WorkID != "work-1" {
		t.Fatalf("render = %+v, want the message and publication of the relay", out)
	}
	if rel.got.Op != workconvv1.AssistantRelayRender || rel.got.Kind != workconvv1.WorkFinal || rel.got.Text != "Готово" ||
		rel.got.TextID != "text-1" || rel.got.QuestionID != "" || rel.got.Message != nil || rel.got.Act.Tool != "say" {
		t.Fatalf("render request = %+v, want the render facts of the reply", rel.got)
	}
	if rel.got.Affect == nil || *rel.got.Affect != *affect {
		t.Fatalf("render affect = %+v, want %+v", rel.got.Affect, affect)
	}
}

// TestRelayPreviewReceiptSendsTheMessageAndReturnsTheReceipt: the receipt request carries the exact message and returns its receipt.
func TestRelayPreviewReceiptSendsTheMessageAndReturnsTheReceipt(t *testing.T) {
	rel := &fakeRelay{resp: workconvv1.AssistantRelayResponse{
		Header: wire.V1(), Op: workconvv1.AssistantRelayPreview, Outcome: workconvv1.AssistantRelayOK,
		Receipt: &workconvv1.PreviewReceipt{Token: "receipt-1"},
	}}
	msg := workconvv1.VisibleWorkMessageV1{TextID: "text-1"}
	receipt, err := relayPreview{client: rel}.Receipt(context.Background(), previewAct(), msg)
	if err != nil {
		t.Fatalf("receipt: %v", err)
	}
	if receipt.Token != "receipt-1" {
		t.Fatalf("receipt = %+v, want the receipt of the relay", receipt)
	}
	if rel.got.Op != workconvv1.AssistantRelayPreview || rel.got.Message == nil || rel.got.Message.TextID != "text-1" {
		t.Fatalf("receipt request = %+v, want the preview of the message", rel.got)
	}
}

// TestRelayPreviewUnavailableLeavesTheActionDenied: a neighbour that does not answer denies the visible action with preview_unavailable.
func TestRelayPreviewUnavailableLeavesTheActionDenied(t *testing.T) {
	rel := &fakeRelay{err: fmt.Errorf("worklocalbroker: /v1/assistant: %w", worklocalbroker.ErrUnavailable)}
	p := relayPreview{client: rel}
	if _, err := p.Render(context.Background(), previewAct(), workconvv1.WorkFinal, "x", nil, "t", ""); !errors.Is(err, workruntime.ErrAssistantPreviewUnavailable) {
		t.Fatalf("render with an unavailable neighbour: %v, want ErrAssistantPreviewUnavailable", err)
	}
	if _, err := p.Receipt(context.Background(), previewAct(), workconvv1.VisibleWorkMessageV1{}); !errors.Is(err, workruntime.ErrAssistantPreviewUnavailable) {
		t.Fatalf("receipt with an unavailable neighbour: %v, want ErrAssistantPreviewUnavailable", err)
	}
}

// TestRelayPreviewRefusalsAreErrorsNeverReceipts: a refusal of the scope, a conflict, an invalid request or a foreign answer is an
// error, even when the fake also carries an ok answer.
func TestRelayPreviewRefusalsAreErrorsNeverReceipts(t *testing.T) {
	ok := workconvv1.AssistantRelayResponse{Header: wire.V1(), Outcome: workconvv1.AssistantRelayOK, Receipt: &workconvv1.PreviewReceipt{Token: "x"}}
	refusals := []error{worklocalbroker.ErrForbidden, worklocalbroker.ErrUnauthorized, worklocalbroker.ErrConflict, worklocalbroker.ErrInvalid, worklocalbroker.ErrBadResponse}
	for _, refusal := range refusals {
		rel := &fakeRelay{resp: ok, err: refusal}
		p := relayPreview{client: rel}
		if _, err := p.Receipt(context.Background(), previewAct(), workconvv1.VisibleWorkMessageV1{}); err == nil || errors.Is(err, workruntime.ErrAssistantPreviewUnavailable) {
			t.Fatalf("receipt after %v: %v, want an error that is not preview_unavailable", refusal, err)
		}
		if _, err := p.Render(context.Background(), previewAct(), workconvv1.WorkFinal, "x", nil, "t", ""); err == nil || errors.Is(err, workruntime.ErrAssistantPreviewUnavailable) {
			t.Fatalf("render after %v: %v, want an error that is not preview_unavailable", refusal, err)
		}
	}
}

// TestRelayPreviewAnswerWithoutAResultIsNotSuccess: an answer that is not ok, or an ok answer without its result, never yields a
// message or a receipt.
func TestRelayPreviewAnswerWithoutAResultIsNotSuccess(t *testing.T) {
	notOK := &fakeRelay{resp: workconvv1.AssistantRelayResponse{Header: wire.V1(), Outcome: workconvv1.AssistantRelayUnavailable}}
	if _, err := (relayPreview{client: notOK}).Render(context.Background(), previewAct(), workconvv1.WorkFinal, "x", nil, "t", ""); !errors.Is(err, workruntime.ErrAssistantPreviewUnavailable) {
		t.Fatalf("render with a refused outcome: %v, want ErrAssistantPreviewUnavailable", err)
	}
	emptyOK := &fakeRelay{resp: workconvv1.AssistantRelayResponse{Header: wire.V1(), Outcome: workconvv1.AssistantRelayOK}}
	if _, err := (relayPreview{client: emptyOK}).Render(context.Background(), previewAct(), workconvv1.WorkFinal, "x", nil, "t", ""); err == nil {
		t.Fatal("render of an ok answer without a message succeeded")
	}
	if _, err := (relayPreview{client: emptyOK}).Receipt(context.Background(), previewAct(), workconvv1.VisibleWorkMessageV1{}); err == nil {
		t.Fatal("receipt of an ok answer without a receipt succeeded")
	}
}

// TestRelayPreviewWithoutClientIsUnavailable: a lane without a client refuses every visible message.
func TestRelayPreviewWithoutClientIsUnavailable(t *testing.T) {
	var p relayPreview
	if _, err := p.Render(context.Background(), previewAct(), workconvv1.WorkFinal, "x", nil, "t", ""); !errors.Is(err, workruntime.ErrAssistantPreviewUnavailable) {
		t.Fatalf("render without a client: %v, want ErrAssistantPreviewUnavailable", err)
	}
	if _, err := p.Receipt(context.Background(), previewAct(), workconvv1.VisibleWorkMessageV1{}); !errors.Is(err, workruntime.ErrAssistantPreviewUnavailable) {
		t.Fatalf("receipt without a client: %v, want ErrAssistantPreviewUnavailable", err)
	}
}
