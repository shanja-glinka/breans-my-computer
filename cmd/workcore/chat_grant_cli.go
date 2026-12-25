package main

import (
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localchatv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

func chatGrantCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "issue" && args[0] != "revoke") {
		say(stderr, "workcore chat-grant: choose issue or revoke\n")
		return exitUsage
	}
	issue := args[0] == "issue"
	fs, data := newFlags("chat-grant "+args[0], stderr)
	chat := fs.String("chat", "", "local Chat ID")
	owner := fs.String("owner", "", "owner of this Chat")
	agent := fs.String("agent", "", "exact local agent definition in this Chat")
	file := fs.String("credential-file", "", "new private credential file")
	recipients := fs.String("recipients", "", "comma-separated local agent IDs allowed to receive posts")
	broadcast := fs.Bool("broadcast", false, "allow broadcasting to the selected recipients")
	read := fs.Bool("read-history", false, "allow reading this agent's own and addressed posts")
	execute := fs.Bool("execute-own-turns", false, "allow claiming and completing this agent's ready turns")
	schedule := fs.Bool("schedule-own", false, "allow scheduling this agent's own turns with --execute-own-turns")
	request := fs.String("request-recipient", "", "allow making a ready turn for this exact recipient")
	if err := fs.Parse(args[1:]); err != nil {
		return exitUsage
	}
	if fs.NArg() != 0 || *chat == "" || *owner == "" || *agent == "" ||
		(issue && (*file == "" || (*recipients == "" && !*read && !*execute) || (*schedule && !*execute))) ||
		(!issue && (*file != "" || *recipients != "" || *broadcast || *read || *execute || *schedule || *request != "")) {
		say(stderr, "workcore chat-grant: use --chat, --owner and --agent, plus --credential-file and at least one capability for issue\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore chat-grant: %v\n", err)
		return exitUsage
	}
	client := clientOf(cfg)
	if !issue {
		p, err := json.Marshal(localchatv1.RevokePayload{AgentID: *agent})
		if err != nil {
			return exitFailure
		}
		return sendRequest(ctx, client, workv1.Request{Op: localchatv1.OpRevoke, ChatID: *chat, Actor: *owner, Payload: p}, stdout, stderr)
	}
	digest, err := writeAgentCredential(*file, workv1.AgentPostCredential{ChatID: *chat, ParticipantID: *agent, ExecuteChatTurns: *execute, ScheduleChatOwn: *schedule})
	if err != nil {
		say(stderr, "workcore chat-grant: could not write a new private credential file: %v\n", err)
		return exitFailure
	}
	var allowed []string
	if *recipients != "" {
		allowed = strings.Split(*recipients, ",")
	}
	p, err := json.Marshal(localchatv1.GrantPayload{
		AgentID: *agent, Digest: digest, Recipients: allowed, Broadcast: *broadcast, ReadHistory: *read, ExecuteOwnTurns: *execute, ScheduleOwn: *schedule, RequestRecipient: *request,
	})
	if err != nil {
		return exitFailure
	}
	code := sendRequest(ctx, client, workv1.Request{Op: localchatv1.OpGrant, ChatID: *chat, Actor: *owner, Payload: p}, stdout, stderr)
	if code != exitOK {
		say(stderr, "workcore chat-grant: credential file retained, revoke the grant before discarding it if the outcome is unknown\n")
	}
	return code
}

func chatPlanEvent(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("chat-plan-event", stderr)
	chat := fs.String("chat", "", "local Chat ID")
	owner := fs.String("owner", "", "owner of this Chat")
	key := fs.String("key", "", "named event key")
	event := fs.String("event-id", "", "stable event ID for replay")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 0 || *chat == "" || *owner == "" || *key == "" || *event == "" {
		say(stderr, "workcore chat-plan-event: use --chat, --owner, --key and --event-id\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore chat-plan-event: %v\n", err)
		return exitUsage
	}
	p, err := json.Marshal(localchatv1.PlanEventPayload{EventID: *event, EventKey: *key})
	if err != nil {
		return exitFailure
	}
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: localchatv1.OpPlanEvent, ChatID: *chat, Actor: *owner, Payload: p}, stdout, stderr)
}
