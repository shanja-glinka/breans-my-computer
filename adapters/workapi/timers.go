package workapi

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

func (s *Server) scheduleTimer(ctx context.Context, req workv1.Request) workv1.Response {
	if s.deps.Timers == nil {
		return failed(workv1.CodeInvalidRequest, "timer operations are unavailable")
	}
	if req.WorkID == "" || req.CommandID != "" || req.Actor != "" {
		return failed(workv1.CodeInvalidRequest, "timer schedule names only a work and timer payload")
	}
	var payload workv1.TimerSchedulePayload
	if err := decodeStrict(req.Payload, &payload); err != nil || checkID(payload.EventID) != nil || checkText(payload.At, 64) != nil || checkBody(payload.Text) != nil {
		return failed(workv1.CodeInvalidRequest, "the timer payload does not fit the operation")
	}
	timer, err := s.deps.Timers.Schedule(ctx, req.WorkID, payload)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: timerFailure(err)}
	}
	return workv1.Response{V: workv1.Version, Timer: &timer}
}

func (s *Server) listTimers(ctx context.Context, req workv1.Request) workv1.Response {
	if s.deps.Timers == nil {
		return failed(workv1.CodeInvalidRequest, "timer operations are unavailable")
	}
	if req.WorkID == "" || req.CommandID != "" || req.Actor != "" || decodeStrict(req.Payload, &struct{}{}) != nil {
		return failed(workv1.CodeInvalidRequest, "timer list names only a work")
	}
	timers, err := s.deps.Timers.List(ctx, req.WorkID)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: timerFailure(err)}
	}
	return workv1.Response{V: workv1.Version, Timers: &timers}
}

func (s *Server) inspectTimer(ctx context.Context, req workv1.Request) workv1.Response {
	if s.deps.Timers == nil {
		return failed(workv1.CodeInvalidRequest, "timer operations are unavailable")
	}
	payload, err := timerIDPayload(req)
	if err != nil {
		return failed(workv1.CodeInvalidRequest, "timer inspect names a work and event id")
	}
	timer, err := s.deps.Timers.Inspect(ctx, req.WorkID, payload.EventID)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: timerFailure(err)}
	}
	return workv1.Response{V: workv1.Version, Timer: &timer}
}

func (s *Server) cancelTimer(ctx context.Context, req workv1.Request) workv1.Response {
	if s.deps.Timers == nil {
		return failed(workv1.CodeInvalidRequest, "timer operations are unavailable")
	}
	payload, err := timerIDPayload(req)
	if err != nil {
		return failed(workv1.CodeInvalidRequest, "timer cancel names a work and event id")
	}
	timer, err := s.deps.Timers.Cancel(ctx, req.WorkID, payload.EventID)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: timerFailure(err)}
	}
	return workv1.Response{V: workv1.Version, Timer: &timer}
}

func timerIDPayload(req workv1.Request) (workv1.TimerIDPayload, error) {
	var payload workv1.TimerIDPayload
	if req.WorkID == "" || req.CommandID != "" || req.Actor != "" || decodeStrict(req.Payload, &payload) != nil || checkID(payload.EventID) != nil {
		return workv1.TimerIDPayload{}, errInvalidPayload
	}
	return payload, nil
}

func timerFailure(err error) *workv1.Error {
	if errors.Is(err, workruntime.ErrNoDuty) {
		return &workv1.Error{Code: workv1.CodeTimerDutyUnavailable, Message: "the work has no participant with a duty role"}
	}
	return failure(err)
}
