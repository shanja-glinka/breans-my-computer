package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workmcp"
)

// messagePayload is the payload of the accept_message command.
type messagePayload struct {
	ItemID            string `json:"item_id,omitempty"`
	MessageID         string `json:"message_id"`
	Text              string `json:"text"`
	AddressedTo       string `json:"addressed_to,omitempty"`
	ReplyToQuestionID string `json:"reply_to_question_id,omitempty"`
}

// stopPayload is the payload of the stop command.
type stopPayload struct {
	ItemID string `json:"item_id"`
}

// registerWork sends the register_work operation with the work configuration of a JSON file, or with the assembly
// revision the work is registered with (IMPL-067 B4 item 4).
func registerWork(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("register", stderr)
	file := fs.String("file", "", "JSON file with the work configuration")
	assembly := fs.String("assembly", "", "id of the assembly revision to register the work with; the composition comes from Core. For a work that is registered already a new revision is a re-registration: scheduled attempts keep their old snapshot")
	workspace := fs.String("workspace", "", "work folder on this computer, with --assembly; its path never leaves the computer. A re-registration keeps the folder unless this is given")
	workFlag := fs.String("work", "", "id of the work, with --assembly")
	owner := fs.String("owner", "", "owner of the work, with --assembly")
	maxParallel := fs.Int("max-parallel", 0, "attempts one participant runs at once, with --assembly; 0 means the default")
	maxAttempts := fs.Int("max-attempts", 0, "attempts one item may use, with --assembly; 0 means the default")
	policyCap := fs.Int("cooperator-turns-per-hour", 0, "explicit cooperator cap for a policy-only registration")
	expectedRevision := fs.String("expect-revision", "", "expected current configuration revision for a local cooperator or policy change")
	expectedPolicy := fs.String("expect-policy-digest", "", "expected current sha256 service-policy digest")
	newRevision := fs.String("config-revision", "", "fresh immutable configuration revision for a local cooperator or policy change")
	localCooperator := fs.String("local-cooperator", "", "participant to select as the cooperator of an existing local Work")
	commandFlag := fs.String("command-id", "", "command id to send; generated when empty")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore register: %v\n", err)
		return exitUsage
	}
	if *localCooperator != "" {
		if *expectedRevision == "" || *newRevision == "" || *workFlag == "" || *owner == "" || *assembly != "" || *workspace != "" || *file != "" || *policyCap != 0 || *expectedPolicy != "" || *maxParallel != 0 || *maxAttempts != 0 {
			say(stderr, "workcore register: a local cooperator change needs --work, --owner, --local-cooperator, --expect-revision and --config-revision\n")
			return exitUsage
		}
		id, err := commandID(*commandFlag, stderr)
		if err != nil {
			return exitFailure
		}
		payload, err := json.Marshal(workapi.LocalCooperatorPayload(*owner, *newRevision, *expectedRevision, *localCooperator))
		if err != nil {
			return exitFailure
		}
		return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpRegisterWork, WorkID: *workFlag, CommandID: id, Payload: payload}, stdout, stderr)
	}
	if *policyCap != 0 || *expectedRevision != "" || *expectedPolicy != "" || *newRevision != "" {
		if *policyCap < 1 || *expectedRevision == "" || *expectedPolicy == "" || *newRevision == "" || *workFlag == "" || *owner == "" || *assembly != "" || *workspace != "" || *file != "" || *maxParallel != 0 || *maxAttempts != 0 {
			say(stderr, "workcore register: a policy revision needs --work, --owner, --config-revision, --expect-revision, --expect-policy-digest and --cooperator-turns-per-hour only\n")
			return exitUsage
		}
		id, err := commandID(*commandFlag, stderr)
		if err != nil {
			return exitFailure
		}
		payload, err := json.Marshal(map[string]any{"owner_id": *owner, "config_revision": *newRevision, "policy_change": map[string]any{"previousRevision": *expectedRevision, "previousPolicyDigest": *expectedPolicy, "cooperatorTurnsPerHour": *policyCap}})
		if err != nil {
			return exitFailure
		}
		return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpRegisterWork, WorkID: *workFlag, CommandID: id, Payload: payload}, stdout, stderr)
	}
	if *assembly != "" {
		return registerAssembly(ctx, cfg, assemblyFlags{
			file: *file, assembly: *assembly, workspace: *workspace, work: *workFlag, owner: *owner,
			limits: workv1.Limits{MaxParallelPerParticipant: *maxParallel, MaxAttempts: *maxAttempts}, command: *commandFlag,
		}, stdout, stderr)
	}
	if *workspace != "" || *workFlag != "" || *owner != "" {
		say(stderr, "workcore register: --workspace, --work and --owner go with --assembly\n")
		return exitUsage
	}
	if *file == "" {
		say(stderr, "workcore register: --file or --assembly is needed\n")
		return exitUsage
	}
	raw, err := os.ReadFile(filepath.Clean(*file))
	if err != nil {
		say(stderr, "workcore register: the file could not be read: %v\n", err)
		return exitFailure
	}
	var work workv1.WorkConfig
	if err := json.Unmarshal(raw, &work); err != nil {
		say(stderr, "workcore register: the file is not a work configuration\n")
		return exitUsage
	}
	if work.ID == "" {
		say(stderr, "workcore register: the file names no work id\n")
		return exitUsage
	}
	payload, err := json.Marshal(work)
	if err != nil {
		say(stderr, "workcore register: the configuration could not be encoded\n")
		return exitFailure
	}
	id, err := commandID(*commandFlag, stderr)
	if err != nil {
		say(stderr, "workcore register: %v\n", err)
		return exitFailure
	}
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpRegisterWork, WorkID: work.ID, CommandID: id, Payload: payload}, stdout, stderr)
}

// assemblyFlags are the flags of a registration from an assembly revision.
type assemblyFlags struct {
	file, assembly, workspace, work, owner, command string
	limits                                          workv1.Limits
}

// registerAssembly sends the register_work operation for an assembly revision. The work core fetches the composition
// from Core, checks the work folder and registers the work with the folder mode only. The path is made absolute here,
// because the work core has another working directory; it is sent over the local socket and printed nowhere.
func registerAssembly(ctx context.Context, cfg config.WorkCoreConfig, f assemblyFlags, stdout, stderr io.Writer) int {
	if f.file != "" || f.work == "" || f.owner == "" {
		say(stderr, "workcore register: --assembly needs --work and --owner and takes no --file\n")
		return exitUsage
	}
	path := ""
	if f.workspace != "" {
		abs, err := filepath.Abs(f.workspace)
		if err != nil {
			say(stderr, "workcore register: the work folder is not a usable path\n")
			return exitUsage
		}
		path = abs
	}
	payload, err := json.Marshal(workapi.RegisterPayload(f.owner, f.assembly, path, f.limits))
	if err != nil {
		say(stderr, "workcore register: the request could not be encoded\n")
		return exitFailure
	}
	id, err := commandID(f.command, stderr)
	if err != nil {
		say(stderr, "workcore register: %v\n", err)
		return exitFailure
	}
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpRegisterWork, WorkID: f.work, CommandID: id, Payload: payload}, stdout, stderr)
}

// dutyEvent sends a duty event of a work: the work core accepts it as a message of the system to the duty slot of the
// work (IMPL-067 B4 N7). The event id names the event, so sending the same event again, also after a restart, creates no
// second item.
func dutyEvent(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("duty", stderr)
	workID := fs.String("work", "", "work id")
	eventID := fs.String("event-id", "", "id of the event; the same id is the same event")
	text := fs.String("text", "", "what the duty slot is asked to do")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" || *eventID == "" || *text == "" {
		say(stderr, "workcore duty: --work, --event-id and --text are needed\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore duty: %v\n", err)
		return exitUsage
	}
	payload, err := json.Marshal(workapi.DutyPayload(*eventID, *text))
	if err != nil {
		return exitFailure
	}
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workapi.OpDuty, WorkID: *workID, Payload: payload}, stdout, stderr)
}

// sendMessage sends the accept_message command: a new item, or a reply that continues the item of a question.
func sendMessage(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("send", stderr)
	workID := fs.String("work", "", "work id")
	to := fs.String("to", "", "participant the message is addressed to; empty addresses the representative")
	text := fs.String("text", "", "message text")
	actor := fs.String("actor", "", "sender; the owner of the work when empty")
	replyTo := fs.String("reply-to-question", "", "question this message answers")
	messageFlag := fs.String("message-id", "", "message id; generated when empty")
	itemFlag := fs.String("item-id", "", "id of a new item; generated when empty")
	commandFlag := fs.String("command-id", "", "command id to send; generated when empty")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" || *text == "" {
		say(stderr, "workcore send: --work and --text are needed\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore send: %v\n", err)
		return exitUsage
	}
	cmdID, err := commandID(*commandFlag, stderr)
	if err != nil {
		say(stderr, "workcore send: %v\n", err)
		return exitFailure
	}
	messageID, itemID := sendIDs(cmdID, *messageFlag, *itemFlag)
	say(stderr, "message id: %s\nitem id: %s\n", messageID, itemID)
	client := clientOf(cfg)
	sender, code := actorOf(ctx, client, *workID, *actor, stderr)
	if code != exitOK {
		return code
	}
	payload, err := json.Marshal(messagePayload{ItemID: itemID, MessageID: messageID, Text: *text, AddressedTo: *to, ReplyToQuestionID: *replyTo})
	if err != nil {
		return exitFailure
	}
	return sendRequest(ctx, client, workv1.Request{Op: workv1.OpAcceptMessage, WorkID: *workID, CommandID: cmdID, Actor: sender, Payload: payload}, stdout, stderr)
}

// stopItem sends the stop command for one item.
func stopItem(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("stop", stderr)
	workID := fs.String("work", "", "work id")
	item := fs.String("item", "", "item id to stop")
	actor := fs.String("actor", "", "actor; the owner of the work when empty")
	commandFlag := fs.String("command-id", "", "command id to send; generated when empty")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" || *item == "" {
		say(stderr, "workcore stop: --work and --item are needed\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore stop: %v\n", err)
		return exitUsage
	}
	client := clientOf(cfg)
	sender, code := actorOf(ctx, client, *workID, *actor, stderr)
	if code != exitOK {
		return code
	}
	payload, err := json.Marshal(stopPayload{ItemID: *item})
	if err != nil {
		return exitFailure
	}
	id, err := commandID(*commandFlag, stderr)
	if err != nil {
		say(stderr, "workcore stop: %v\n", err)
		return exitFailure
	}
	return sendRequest(ctx, client, workv1.Request{Op: "stop", WorkID: *workID, CommandID: id, Actor: sender, Payload: payload}, stdout, stderr)
}

// readState prints the state of one work.
func readState(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("state", stderr)
	workID := fs.String("work", "", "work id")
	after := fs.String("after", "", "cursor: the next_after of the previous page; empty starts at the first item")
	limit := fs.Int("limit", 0, "items per page, 1 to 500; 0 means 200")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" {
		say(stderr, "workcore state: --work is needed\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore state: %v\n", err)
		return exitUsage
	}
	payload, err := pageRequest(*after, *limit)
	if err != nil {
		return exitFailure
	}
	say(stderr, "one page of the state; the texts are not in it (*_bytes are their lengths). next_after is the --after of the next page. Read texts with: message, item, question or result\n")
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpLoad, WorkID: *workID, Payload: payload}, stdout, stderr)
}

// rebindWork moves a work bound to another computer to this one: the owner's explicit action (IMPL-067 B3b R3). The
// command id names the move, so a retry with the same --command-id returns the receipt of the first move.
func rebindWork(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("rebind", stderr)
	workID := fs.String("work", "", "work id")
	commandFlag := fs.String("command-id", "", "command id to send; generated when empty")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" {
		say(stderr, "workcore rebind: --work is needed\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore rebind: %v\n", err)
		return exitUsage
	}
	id, err := commandID(*commandFlag, stderr)
	if err != nil {
		say(stderr, "workcore rebind: %v\n", err)
		return exitFailure
	}
	code := sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpRebind, WorkID: *workID, CommandID: id}, stdout, stderr)
	switch code {
	case exitUnreachable:
		say(stderr, "workcore rebind: the move needs the link to Core: start the work core with workcore serve --executor=core\n")
	case exitFailure:
		say(stderr, "workcore rebind: the move is not confirmed; run it again with --command-id %s, which returns the receipt of the first move when it was applied\n", id)
	}
	return code
}

// readMessages prints one page of the kept messages of a work.
func readMessages(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("messages", stderr)
	workID := fs.String("work", "", "work id")
	after := fs.String("after", "", "cursor: the next_after of the previous page; empty starts at the first message")
	limit := fs.Int("limit", 0, "messages per page, 1 to 500; 0 means 200")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" {
		say(stderr, "workcore messages: --work is needed\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore messages: %v\n", err)
		return exitUsage
	}
	payload, err := pageRequest(*after, *limit)
	if err != nil {
		return exitFailure
	}
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpMessages, WorkID: *workID, Payload: payload}, stdout, stderr)
}

// readItem prints the goal text of one item of a work.
func readItem(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("item", stderr)
	workID := fs.String("work", "", "work id")
	itemID := fs.String("id", "", "item id")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" || *itemID == "" {
		say(stderr, "workcore item: --work and --id are needed\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore item: %v\n", err)
		return exitUsage
	}
	payload, err := json.Marshal(map[string]string{"item_id": *itemID})
	if err != nil {
		return exitFailure
	}
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpItem, WorkID: *workID, Payload: payload}, stdout, stderr)
}

// readQuestion prints the text of one question of a work.
func readQuestion(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("question", stderr)
	workID := fs.String("work", "", "work id")
	questionID := fs.String("id", "", "question id")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" || *questionID == "" {
		say(stderr, "workcore question: --work and --id are needed\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore question: %v\n", err)
		return exitUsage
	}
	payload, err := json.Marshal(map[string]string{"question_id": *questionID})
	if err != nil {
		return exitFailure
	}
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpQuestion, WorkID: *workID, Payload: payload}, stdout, stderr)
}

// pageRequest returns the payload of a page request: the cursor when it is not empty, and the limit when it is not
// zero. The work core checks both, so an out-of-range limit is refused by the core and not by the command.
func pageRequest(after string, limit int) (json.RawMessage, error) {
	page := map[string]any{}
	if after != "" {
		page["after"] = after
	}
	if limit != 0 {
		page["limit"] = limit
	}
	return json.Marshal(page)
}

// readMessage prints the text of one kept message of a work.
func readMessage(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("message", stderr)
	workID := fs.String("work", "", "work id")
	messageID := fs.String("id", "", "message id")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" || *messageID == "" {
		say(stderr, "workcore message: --work and --id are needed\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore message: %v\n", err)
		return exitUsage
	}
	payload, err := json.Marshal(map[string]string{"message_id": *messageID})
	if err != nil {
		return exitFailure
	}
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpMessage, WorkID: *workID, Payload: payload}, stdout, stderr)
}

// readResult prints the text and the evidence of the result of one execution request of a work.
func readResult(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("result", stderr)
	workID := fs.String("work", "", "work id")
	requestID := fs.String("execution-request", "", "execution request id of the attempt")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" || *requestID == "" {
		say(stderr, "workcore result: --work and --execution-request are needed\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore result: %v\n", err)
		return exitUsage
	}
	payload, err := json.Marshal(map[string]string{"execution_request_id": *requestID})
	if err != nil {
		return exitFailure
	}
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpResult, WorkID: *workID, Payload: payload}, stdout, stderr)
}

// readHistory prints one page of the full history of one item: its attempts, its questions or its dependency ids.
func readHistory(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("history", stderr)
	workID := fs.String("work", "", "work id")
	itemID := fs.String("item", "", "item id")
	kind := fs.String("kind", "", "list to read: attempts, questions or dependencies")
	after := fs.String("after", "", "cursor: the next_after of the previous page; empty starts at the first entry")
	limit := fs.Int("limit", 0, "entries per page, 1 to 500; 0 means 200")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" || *itemID == "" || *kind == "" {
		say(stderr, "workcore history: --work, --item and --kind are needed\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore history: %v\n", err)
		return exitUsage
	}
	payload, err := historyRequest(*itemID, *kind, *after, *limit)
	if err != nil {
		return exitFailure
	}
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpHistory, WorkID: *workID, Payload: payload}, stdout, stderr)
}

// historyRequest returns the payload of a history request: the item and the list always, the cursor when it is not
// empty, and the limit when it is not zero. The work core checks them.
func historyRequest(itemID, kind, after string, limit int) (json.RawMessage, error) {
	payload := map[string]any{"item_id": itemID, "kind": kind}
	if after != "" {
		payload["after"] = after
	}
	if limit != 0 {
		payload["limit"] = limit
	}
	return json.Marshal(payload)
}

// listWorks prints the ids of the registered works.
func listWorks(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("works", stderr)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore works: %v\n", err)
		return exitUsage
	}
	return sendRequest(ctx, clientOf(cfg), workv1.Request{Op: workv1.OpWorks}, stdout, stderr)
}

// runCommand sends any command with a JSON payload, for the commands without a dedicated subcommand.
func runCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, data := newFlags("command", stderr)
	workID := fs.String("work", "", "work id")
	op := fs.String("op", "", "command name, for example assign or accept_result")
	payload := fs.String("payload", "{}", "command payload as a JSON object")
	actor := fs.String("actor", "", "actor; the owner of the work when empty")
	commandFlag := fs.String("command-id", "", "command id to send; generated when empty")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workID == "" || *op == "" {
		say(stderr, "workcore command: --work and --op are needed\n")
		return exitUsage
	}
	if !json.Valid([]byte(*payload)) {
		say(stderr, "workcore command: --payload is not JSON\n")
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore command: %v\n", err)
		return exitUsage
	}
	client := clientOf(cfg)
	sender, code := actorOf(ctx, client, *workID, *actor, stderr)
	if code != exitOK {
		return code
	}
	id, err := commandID(*commandFlag, stderr)
	if err != nil {
		say(stderr, "workcore command: %v\n", err)
		return exitFailure
	}
	return sendRequest(ctx, client, workv1.Request{Op: *op, WorkID: *workID, CommandID: id, Actor: sender, Payload: json.RawMessage(*payload)}, stdout, stderr)
}

// serveMCP serves the work tools over MCP stdio. Its standard output carries the protocol, so it writes
// nothing else there.
func serveMCP(ctx context.Context, args []string, stderr io.Writer) int {
	fs, data := newFlags("mcp", stderr)
	var credentialFile string
	fs.Func("agent-credential-file", "serve only the scoped agent tools from this private file", func(path string) error {
		if path == "" {
			return errors.New("--agent-credential-file needs a nonempty path")
		}
		credentialFile = path
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	cfg, err := loadConfig(*data)
	if err != nil {
		say(stderr, "workcore mcp: %v\n", err)
		return exitUsage
	}
	if fs.NArg() != 0 {
		return exitUsage
	}
	client, ids := clientOf(cfg), idgen.NewRandom()
	var srv *mcp.Server
	if credentialFile == "" {
		srv = workmcp.New(client, ids)
	} else {
		credential, err := readAgentCredential(credentialFile)
		if err != nil {
			say(stderr, "workcore mcp: cannot read the agent credential file: %v\n", err)
			return exitUsage
		}
		if credential.ChatID != "" {
			srv = workmcp.NewLocalChat(client, ids, credential)
		} else {
			srv = workmcp.NewAgentPoster(client, ids, credential)
		}
	}
	if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
		say(stderr, "workcore mcp: %v\n", err)
		return exitFailure
	}
	return exitOK
}

// clientOf returns the socket client of the work core in the configured data directory. It opens no database.
func clientOf(cfg config.WorkCoreConfig) *workapi.Client {
	return workapi.NewClient(cfg.SocketPath(), cfg.RequestTimeout)
}

// sendRequest sends one request, prints the answer and returns its exit code. A core that does not answer is exit 4.
// The hint of a state answer for a work bound to another computer is printed on stderr after the answer.
func sendRequest(ctx context.Context, client *workapi.Client, req workv1.Request, stdout, stderr io.Writer) int {
	resp, err := client.Do(ctx, req)
	if err != nil {
		say(stderr, "the work core did not answer (%v); start it with workcore serve --executor=none\n", err)
		return exitUnreachable
	}
	printAnswer(stdout, resp)
	if resp.State != nil && resp.State.Projection.Hint != "" {
		say(stderr, "workcore: %s\n", resp.State.Projection.Hint)
	}
	return exitFor(resp)
}

// actorOf returns the actor a command is sent with: the given one, or the owner of the work read from the
// core. The exit code is non-zero when no actor could be found.
func actorOf(ctx context.Context, client *workapi.Client, workID, given string, stderr io.Writer) (actor string, code int) {
	if given != "" {
		return given, exitOK
	}
	w, code := readOwnedWork(ctx, client, workID, stderr)
	if code != exitOK {
		return "", code
	}
	return w.OwnerID, exitOK
}

func readOwnedWork(ctx context.Context, client *workapi.Client, workID string, stderr io.Writer) (w *workv1.WorkConfig, code int) {
	resp, err := client.Do(ctx, workv1.Request{Op: workv1.OpLoad, WorkID: workID})
	if err != nil {
		say(stderr, "the work core did not answer (%v); start it with workcore serve --executor=none\n", err)
		return nil, exitUnreachable
	}
	if resp.Error != nil {
		say(stderr, "workcore: the owner of the work could not be read: %s\n", resp.Error.Message)
		return nil, exitFor(resp)
	}
	if resp.State == nil || resp.State.Work.OwnerID == "" {
		say(stderr, "workcore: the work names no owner to send the command as\n")
		return nil, exitFailure
	}
	return &resp.State.Work, exitOK
}

// newID returns the given id, or a generated one when the flag is empty.
func newID(given string) (string, error) {
	if given != "" {
		return given, nil
	}
	return idgen.NewRandom().NewID()
}

// commandID returns the id a command is sent with and prints it to stderr, so that a retry can reuse it
// with --command-id. It is printed before the command is sent.
func commandID(given string, stderr io.Writer) (string, error) {
	id, err := newID(given)
	if err != nil {
		return "", err
	}
	say(stderr, "command id: %s\n", id)
	return id, nil
}

// sendIDs returns the message id and the item id of a send. An id the flags name is kept. Any other id is
// derived from the command id (workids), so a repeated send with the same --command-id names the same message and
// item and gets the receipt of its first application instead of a fingerprint conflict.
func sendIDs(cmdID, messageID, itemID string) (msgID, newItemID string) {
	msgID, newItemID = messageID, itemID
	if msgID == "" {
		msgID = workids.MessageID(cmdID)
	}
	if newItemID == "" {
		newItemID = workids.ItemID(cmdID)
	}
	return msgID, newItemID
}
