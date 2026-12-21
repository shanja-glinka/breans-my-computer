package main

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// timerCommand dispatches the one-shot local timer subcommands.
func timerCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		say(stderr, "usage: workcore timer schedule|list|inspect|cancel [flags]\n")
		return exitUsage
	}
	switch args[0] {
	case "schedule":
		return scheduleTimer(ctx, args[1:], stdout, stderr)
	case "list":
		return listTimers(ctx, args[1:], stdout, stderr)
	case "inspect":
		return inspectTimer(ctx, args[1:], stdout, stderr)
	case "cancel":
		return cancelTimer(ctx, args[1:], stdout, stderr)
	default:
		say(stderr, "unknown workcore timer command %q; use schedule, list, inspect or cancel\n", args[0])
		return exitUsage
	}
}

// scheduleTimer asks the local core to persist one absolute, future duty event with an explicit id.
func scheduleTimer(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("timer schedule", stderr)
	workID := fs.String("work", "", "registered work with an existing duty role")
	eventID := fs.String("event-id", "", "explicit stable id of this one-shot event")
	at := fs.String("at", "", "absolute due time in RFC3339 format, for example 2026-12-03T15:04:05Z")
	text := fs.String("text", "", "what the existing duty role is asked to do")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" || *eventID == "" || *at == "" || *text == "" {
		say(stderr, "workcore timer schedule: --work, --event-id, --at and --text are needed\n")
		return exitUsage
	}
	if _, err := time.Parse(time.RFC3339Nano, *at); err != nil {
		say(stderr, "workcore timer schedule: --at must be an absolute RFC3339 timestamp\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore timer schedule: %v\n", err)
		return exitUsage
	}
	payload, err := json.Marshal(workv1.TimerSchedulePayload{EventID: *eventID, At: *at, Text: *text})
	if err != nil {
		return exitFailure
	}
	say(stderr, "timer event id: %s\n", *eventID)
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpTimerSchedule, WorkID: *workID, Payload: payload}, stdout, stderr)
}

// listTimers prints active timers of a work. Terminal rows can be read with inspect.
func listTimers(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("timer list", stderr)
	workID := fs.String("work", "", "registered work whose active timers are listed")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" {
		say(stderr, "workcore timer list: --work is needed\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore timer list: %v\n", err)
		return exitUsage
	}
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpTimerList, WorkID: *workID}, stdout, stderr)
}

// inspectTimer prints one timer, including its terminal status if it has already been delivered or refused.
func inspectTimer(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return timerIDCommand(ctx, "inspect", workv1.OpTimerInspect, args, stdout, stderr)
}

// cancelTimer requests cancellation before a timer begins dispatch.
func cancelTimer(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return timerIDCommand(ctx, "cancel", workv1.OpTimerCancel, args, stdout, stderr)
}

func timerIDCommand(ctx context.Context, name, op string, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("timer "+name, stderr)
	workID := fs.String("work", "", "registered work containing the timer")
	eventID := fs.String("event-id", "", "explicit id used to schedule the timer")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" || *eventID == "" {
		say(stderr, "workcore timer %s: --work and --event-id are needed\n", name)
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore timer %s: %v\n", name, err)
		return exitUsage
	}
	payload, err := json.Marshal(workv1.TimerIDPayload{EventID: *eventID})
	if err != nil {
		return exitFailure
	}
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: op, WorkID: *workID, Payload: payload}, stdout, stderr)
}
