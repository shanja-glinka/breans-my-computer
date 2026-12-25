package workapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// OpAssistantAct is the private host callback of one native representative action of a local Work (IMPL-083 phase 4 §5.3). Like the
// participant callbacks it is absent from workv1.Request and from the owner command tool.
const OpAssistantAct = "assistant_act"

// AssistantActs runs one representative action from its compact call. The attempt is proved by the use case from the journal it
// recorded, never from the identity the caller claims.
type AssistantActs interface {
	ExecuteCall(context.Context, workconvv1.ActCall) (workconvv1.ActReceipt, error)
}

type assistantActRequest struct {
	V   int                `json:"v"`
	Op  string             `json:"op"`
	Act workconvv1.ActCall `json:"act"`
}

type assistantActReply struct {
	V       int                    `json:"v"`
	Receipt *workconvv1.ActReceipt `json:"receipt,omitempty"`
	Error   *workv1.Error          `json:"error,omitempty"`
}

// errAssistantActAnswer reports an answer that does not fit the action protocol or does not answer the action it was sent for.
var errAssistantActAnswer = errors.New("workapi: the work core sent an assistant action answer that does not fit the protocol")

// AssistantActError is the refusal the work core gave an action, with its stable protocol code.
type AssistantActError struct {
	// Code is the protocol code of the refusal, such as invalid_request or not_found.
	Code string
}

// Error names the refusal and its code.
func (e AssistantActError) Error() string {
	return "workapi: the work core refused the assistant action: " + e.Code
}

// AssistantAct sends one representative action in its compact form and returns its receipt. A receipt that does not answer this exact
// call is an error.
func (c *Client) AssistantAct(ctx context.Context, act workconvv1.ActCall) (workconvv1.ActReceipt, error) {
	if err := act.Validate(); err != nil {
		return workconvv1.ActReceipt{}, err
	}
	body, err := json.Marshal(assistantActRequest{V: workv1.Version, Op: OpAssistantAct, Act: act})
	if err != nil {
		return workconvv1.ActReceipt{}, fmt.Errorf("encode assistant action: %w", err)
	}
	raw, err := c.exchange(ctx, body)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	var reply assistantActReply
	if json.Unmarshal(raw, &reply) != nil || reply.V != workv1.Version {
		return workconvv1.ActReceipt{}, errAssistantActAnswer
	}
	if reply.Error != nil {
		return workconvv1.ActReceipt{}, AssistantActError{Code: reply.Error.Code}
	}
	if reply.Receipt == nil || !reply.Receipt.MatchesCall(act) {
		return workconvv1.ActReceipt{}, errAssistantActAnswer
	}
	return *reply.Receipt, nil
}

// assistantActAnswer runs the host callback of OpAssistantAct on the private socket. The envelope is decoded strictly, and a receipt
// that does not answer the exact action is an internal error, never returned to the caller. It reports false for any other operation.
func assistantActAnswer(ctx context.Context, body []byte, acts AssistantActs) ([]byte, bool) {
	var probe struct {
		Op string `json:"op"`
	}
	if json.Unmarshal(body, &probe) != nil || probe.Op != OpAssistantAct {
		return nil, false
	}
	reply := assistantActReply{V: workv1.Version}
	var req assistantActRequest
	switch {
	case decodeStrict(body, &req) != nil || req.V != workv1.Version:
		reply.Error = &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the assistant action does not fit the protocol"}
	case acts == nil:
		reply.Error = &workv1.Error{Code: workv1.CodeUnknownOp, Message: "assistant actions are unavailable"}
	default:
		receipt, err := acts.ExecuteCall(ctx, req.Act)
		switch {
		case err != nil:
			reply.Error = assistantActFailure(err)
		case !receipt.MatchesCall(req.Act):
			reply.Error = failure(errAssistantActAnswer)
		default:
			reply.Receipt = &receipt
		}
	}
	raw, err := json.Marshal(reply)
	if err != nil {
		return nil, true
	}
	return raw, true
}

// assistantActFailure maps a refused action to its protocol error. An action that names no live attempt is not_found, and one that does
// not fit the attempt is invalid_request; every other error keeps the mapping of the other operations.
func assistantActFailure(err error) *workv1.Error {
	switch {
	case errors.Is(err, workruntime.ErrAssistantAttemptNotLive):
		return &workv1.Error{Code: workv1.CodeNotFound, Message: "the attempt of the action is not live in this work"}
	case errors.Is(err, workleasev1.ErrInvalid):
		return &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the assistant action does not fit the attempt"}
	}
	return failure(err)
}
