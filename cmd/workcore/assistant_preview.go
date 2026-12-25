package main

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worklocalbroker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// assistantRelayClient is the part of the local lane client that the visible preview needs; *worklocalbroker.Client has it.
type assistantRelayClient interface {
	AssistantRelay(ctx context.Context, req workconvv1.AssistantRelayRequest) (workconvv1.AssistantRelayResponse, error)
}

// errRelayAnswer reports an ok relay answer that lacks the result its operation names. It is an error, never a receipt.
var errRelayAnswer = errors.New("assistant relay answer carries no result of its operation")

// relayPreview is the Messenger side of the visible preview of this work core (IMPL-083 phase 4 L6): Render and Receipt go to Messenger
// through the host on the local lane. A neighbour that cannot answer leaves the action with preview_unavailable; a refusal of the
// scope, a conflict or an invalid request is an error. Nothing reads as success unless the answer carries its result.
type relayPreview struct {
	client assistantRelayClient
}

var (
	_ workruntime.AssistantPreview    = relayPreview{}
	_ workruntime.AssistantExpression = relayPreview{}
)

// Render asks the relay for the canonical message of the reply, with the publication it is staged under.
func (p relayPreview) Render(ctx context.Context, req workconvv1.ActRequest, kind workconvv1.WorkTextKind, text string, affect *workconvv1.RenderAffect, textID, questionID string) (workruntime.AssistantRender, error) {
	resp, err := p.relay(ctx, workconvv1.AssistantRelayRequest{
		Header: wire.V1(), Op: workconvv1.AssistantRelayRender, Act: req, Kind: kind, Text: text, Affect: affect, TextID: textID, QuestionID: questionID,
	})
	if err != nil {
		return workruntime.AssistantRender{}, err
	}
	if resp.Message == nil || resp.Publication == nil {
		return workruntime.AssistantRender{}, errRelayAnswer
	}
	return workruntime.AssistantRender{Message: *resp.Message, Publication: *resp.Publication}, nil
}

// Receipt asks the relay for the receipt of the message that the action presents.
func (p relayPreview) Receipt(ctx context.Context, req workconvv1.ActRequest, message workconvv1.VisibleWorkMessageV1) (workconvv1.PreviewReceipt, error) {
	resp, err := p.relay(ctx, workconvv1.AssistantRelayRequest{
		Header: wire.V1(), Op: workconvv1.AssistantRelayPreview, Act: req, Message: &message,
	})
	if err != nil {
		return workconvv1.PreviewReceipt{}, err
	}
	if resp.Receipt == nil {
		return workconvv1.PreviewReceipt{}, errRelayAnswer
	}
	return *resp.Receipt, nil
}

// Expression puts a reaction of the representative on its message through the relay and returns the conversation's receipt (IMPL-083
// phase 4 R1).
func (p relayPreview) Expression(ctx context.Context, req workconvv1.ActRequest) (workconvv1.ActReceipt, error) {
	resp, err := p.relay(ctx, workconvv1.AssistantRelayRequest{Header: wire.V1(), Op: workconvv1.AssistantRelayExpression, Act: req})
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	if resp.Act == nil {
		return workconvv1.ActReceipt{}, errRelayAnswer
	}
	return *resp.Act, nil
}

// relay sends one relay request. Only an unavailable neighbour, or an answer that is not ok, leaves the action with
// preview_unavailable: a denied receipt that writes nothing. Any other refusal is returned as an error.
func (p relayPreview) relay(ctx context.Context, in workconvv1.AssistantRelayRequest) (workconvv1.AssistantRelayResponse, error) {
	if p.client == nil {
		return workconvv1.AssistantRelayResponse{}, workruntime.ErrAssistantPreviewUnavailable
	}
	resp, err := p.client.AssistantRelay(ctx, in)
	switch {
	case errors.Is(err, worklocalbroker.ErrUnavailable):
		return workconvv1.AssistantRelayResponse{}, workruntime.ErrAssistantPreviewUnavailable
	case err != nil:
		return workconvv1.AssistantRelayResponse{}, err
	case resp.Outcome != workconvv1.AssistantRelayOK:
		return workconvv1.AssistantRelayResponse{}, workruntime.ErrAssistantPreviewUnavailable
	}
	return resp, nil
}
