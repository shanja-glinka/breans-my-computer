package workapi

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localdiscussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localdiscussion"
)

func localDiscussionOp(op string) bool { return op == localdiscussionv1.Op }

func (s *Server) localDiscussion(ctx context.Context, req workv1.Request) workv1.Response {
	if s.deps.LocalDiscussion == nil {
		return failed(workv1.CodeUnknownOp, "local Discussion is unavailable")
	}
	var in localdiscussionv1.Input
	if req.WorkID != "" || req.ChatID != "" || decodeStrict(req.Payload, &in) != nil {
		return failed(workv1.CodeInvalidRequest, localdiscussion.ErrInvalid.Error())
	}
	answer, err := s.deps.LocalDiscussion.Execute(ctx, req.Actor, req.CommandID, in)
	switch {
	case err == nil:
		return workv1.Response{V: workv1.Version, LocalDiscussion: &answer}
	case errors.Is(err, localdiscussion.ErrInvalid):
		return failed(workv1.CodeInvalidRequest, localdiscussion.ErrInvalid.Error())
	case errors.Is(err, localdiscussion.ErrUnauthorized):
		return failed(workv1.CodeUnauthorized, localdiscussion.ErrUnauthorized.Error())
	case errors.Is(err, localdiscussion.ErrCapacity):
		return failed(workv1.CodeTimerLimit, localdiscussion.ErrCapacity.Error())
	case errors.Is(err, localdiscussion.ErrConflict):
		return failed(workv1.CodeFingerprintMismatch, localdiscussion.ErrConflict.Error())
	default:
		return failed(workv1.CodeInternal, "local Discussion transaction was unavailable")
	}
}
