package workapi

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// messagePayload is the payload of the message operation: the id of the kept message to read.
type messagePayload struct {
	MessageID string `json:"message_id"`
}

// itemPayload is the payload of the item operation: the id of the item whose goal to read.
type itemPayload struct {
	ItemID string `json:"item_id"`
}

// questionPayload is the payload of the question operation: the id of the question whose text to read.
type questionPayload struct {
	QuestionID string `json:"question_id"`
}

// resultPayload is the payload of the result operation: the execution request whose result to read.
type resultPayload struct {
	ExecutionRequestID string `json:"execution_request_id"`
}

// message returns the text of the kept message that the payload names. The state is read in full, because
// the projection of a state carries no text; the answer carries this one text only.
func (s *Server) message(ctx context.Context, req workv1.Request) workv1.Response {
	var p messagePayload
	if err := decodeStrict(req.Payload, &p); err != nil || p.MessageID == "" || checkID(p.MessageID) != nil {
		return failed(workv1.CodeInvalidRequest, "the payload does not fit the operation")
	}
	st, err := s.deps.States.Load(ctx, req.WorkID)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	for _, m := range st.Messages {
		if m.ID == p.MessageID {
			return workv1.Response{V: workv1.Version, Message: &workv1.MessageBody{ID: m.ID, Text: m.Text}}
		}
	}
	return failed(workv1.CodeNotFound, "the work holds no message with this id")
}

// item returns the goal text of the item that the payload names.
func (s *Server) item(ctx context.Context, req workv1.Request) workv1.Response {
	var p itemPayload
	if err := decodeStrict(req.Payload, &p); err != nil || p.ItemID == "" || checkID(p.ItemID) != nil {
		return failed(workv1.CodeInvalidRequest, "the payload does not fit the operation")
	}
	st, err := s.deps.States.Load(ctx, req.WorkID)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	for _, it := range st.Items {
		if it.ID == p.ItemID {
			return workv1.Response{V: workv1.Version, Item: &workv1.ItemBody{ID: it.ID, Goal: it.Goal}}
		}
	}
	return failed(workv1.CodeNotFound, "the work holds no item with this id")
}

// question returns the text of the question that the payload names.
func (s *Server) question(ctx context.Context, req workv1.Request) workv1.Response {
	var p questionPayload
	if err := decodeStrict(req.Payload, &p); err != nil || p.QuestionID == "" || checkID(p.QuestionID) != nil {
		return failed(workv1.CodeInvalidRequest, "the payload does not fit the operation")
	}
	st, err := s.deps.States.Load(ctx, req.WorkID)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	for _, q := range st.Questions {
		if q.ID == p.QuestionID {
			return workv1.Response{V: workv1.Version, Question: &workv1.QuestionBody{ID: q.ID, Text: q.Text}}
		}
	}
	return failed(workv1.CodeNotFound, "the work holds no question with this id")
}

// result returns the text and the evidence of the result of the execution request that the payload names. An
// execution request without a submitted result is not found. For the newest result of an item whose fix the review
// approved, the answer is the approved result of the fix (standingResult): it stands for the original item, which the
// owner accepts. The answer names the requested execution request.
func (s *Server) result(ctx context.Context, req workv1.Request) workv1.Response {
	var p resultPayload
	if err := decodeStrict(req.Payload, &p); err != nil || p.ExecutionRequestID == "" || checkID(p.ExecutionRequestID) != nil {
		return failed(workv1.CodeInvalidRequest, "the payload does not fit the operation")
	}
	st, err := s.deps.States.Load(ctx, req.WorkID)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	for _, at := range st.Attempts {
		if at.ExecutionRequestID == p.ExecutionRequestID && at.Result != nil {
			res := standingResult(st, at)
			body := &workv1.ResultBody{
				ExecutionRequestID: at.ExecutionRequestID,
				Text:               res.Text,
				Evidence:           res.Evidence,
			}
			return workv1.Response{V: workv1.Version, Result: body}
		}
	}
	return failed(workv1.CodeNotFound, "the work holds no result of this execution request")
}
