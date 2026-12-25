package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localchat"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

func localPlanEvent(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("agent-plan-event", stderr)
	workID := fs.String("work", "", "local work id")
	key := fs.String("key", "", "event type agreed with the agent")
	eventID := fs.String("event-id", "", "stable event id")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" || *key == "" || *eventID == "" {
		say(stderr, "workcore agent-plan-event requires --work, --key and --event-id\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore agent-plan-event: %v\n", err)
		return exitUsage
	}
	client := clientOf(cfg)
	owner, code := actorOf(ctx, client, *workID, "", stderr)
	if code != exitOK {
		return code
	}
	payload, err := json.Marshal(workv1.LocalPlanEventPayload{Key: *key, EventID: *eventID})
	if err != nil {
		return exitFailure
	}
	return sendRequest(ctx, client, workv1.Request{Op: workv1.OpLocalPlanEvent, WorkID: *workID, Actor: owner, Payload: payload}, stdout, stderr)
}

func runLocalPlans(ctx context.Context, local *workruntime.LocalPlans, chat *localchat.Service, logger *slog.Logger) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		if err := local.Dispatch(ctx); err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "local plans dispatch will retry", slog.Any("error", err))
		}
		if err := chat.Dispatch(ctx); err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "local Chat plans dispatch will retry", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
	return nil
}
