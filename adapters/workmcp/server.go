// Package workmcp exposes the local Work core to MCP clients over stdio (IMPL-067 B2). Its typed tools send
// requests of the work protocol to a running work core through [Caller] and return its answers; they never
// open the database. The first slice serves the owner only, so the MCP client acts with the owner's uid.
package workmcp

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// unreachableRead is the text of a read that the work core did not answer.
const unreachableRead = "the work core did not answer; start it with workcore serve --executor=none"

// unreachableCommand is the failure text of a command that the work core did not answer. The command may have
// been applied, so the text names the retry: the same command id returns the receipt of the first application.
const unreachableCommand = unreachableRead + ". The command may have been applied: retry it with the command_id of this result, and the work core returns the receipt of its first application"

// Caller sends one request of the work protocol to a running work core and returns its answer. The socket
// client of package workapi implements it, so this adapter names no type of another adapter.
type Caller interface {
	Do(ctx context.Context, req workv1.Request) (workv1.Response, error)
}

// commandOps returns the command names the work_command tool accepts, in the order of the protocol.
func commandOps() []string {
	return []string{
		workv1.OpAcceptMessage, workv1.OpAssign, workv1.OpAsk, workv1.OpAnswer, workv1.OpDelegate,
		workv1.OpProposeHandover, workv1.OpAcceptHandover, workv1.OpAcceptResult, workv1.OpStop,
		workv1.OpConfirmStopped, workv1.OpClarify, workv1.OpReconcile,
	}
}

// participant is one member of a work in the register tool.
type participant struct {
	ID          string   `json:"id" jsonschema:"participant id inside the work, at most 128 bytes"`
	AgentID     string   `json:"agent_id,omitempty" jsonschema:"agent definition the participant runs, at most 128 bytes"`
	Roles       []string `json:"roles,omitempty" jsonschema:"role keys held by the participant"`
	DefaultRole string   `json:"default_role,omitempty" jsonschema:"one of the role keys when roles are named"`
}

// registerArgs is the input of the work_register tool.
type registerArgs struct {
	WorkID                    string        `json:"work_id" jsonschema:"id of the new work, at most 128 bytes"`
	CommandID                 string        `json:"command_id,omitempty" jsonschema:"command id; generated when empty and returned in the result. A retry after a failed call must pass it back"`
	OwnerID                   string        `json:"owner_id" jsonschema:"participant id of the owner, who may stop items and accept results"`
	Participants              []participant `json:"participants" jsonschema:"members of the work"`
	RepresentativeID          string        `json:"representative_id,omitempty" jsonschema:"participant that receives messages that name nobody"`
	ConfigRevision            string        `json:"config_revision,omitempty" jsonschema:"opaque revision of the assembly, at most 128 bytes"`
	LocalOnly                 bool          `json:"local_only,omitempty" jsonschema:"keep the Work and its journal on this computer"`
	LocalCooperatorID         string        `json:"local_cooperator_id,omitempty" jsonschema:"ordinary local member explicitly selected as cooperator in a local Work"`
	MaxParallelPerParticipant int           `json:"max_parallel_per_participant" jsonschema:"attempts one participant runs at once"`
	MaxAttempts               int           `json:"max_attempts" jsonschema:"attempts one item may use"`
}

// commandArgs is the input of the work_command tool.
type commandArgs struct {
	WorkID    string         `json:"work_id" jsonschema:"id of the work"`
	Op        string         `json:"op" jsonschema:"command to apply: accept_message, assign, ask, answer, delegate, propose_handover, accept_handover, accept_result, stop, confirm_stopped, clarify or reconcile"`
	Actor     string         `json:"actor" jsonschema:"participant id of the sender; the owner for owner commands"`
	CommandID string         `json:"command_id,omitempty" jsonschema:"command id; generated when empty and returned in the result. A retry after a failed call must pass it back"`
	Payload   map[string]any `json:"payload,omitempty" jsonschema:"fields of the command as a JSON object with snake_case names; every id field is at most 128 bytes"`
}

// stateArgs is the input of the work_state tool: one page of the state of a work.
type stateArgs struct {
	WorkID string `json:"work_id" jsonschema:"id of the work"`
	After  string `json:"after,omitempty" jsonschema:"cursor: the next_after of the previous page; empty starts at the first item"`
	Limit  int    `json:"limit,omitempty" jsonschema:"items per page, 1 to 500; 0 means 200"`
}

// messagesArgs is the input of the work_messages tool: one page of the kept messages of a work.
type messagesArgs struct {
	WorkID string `json:"work_id" jsonschema:"id of the work"`
	After  string `json:"after,omitempty" jsonschema:"cursor: the next_after of the previous page; empty starts at the first message"`
	Limit  int    `json:"limit,omitempty" jsonschema:"messages per page, 1 to 500; 0 means 200"`
}

// messageArgs is the input of the work_message tool.
type messageArgs struct {
	WorkID    string `json:"work_id" jsonschema:"id of the work"`
	MessageID string `json:"message_id" jsonschema:"id of the kept message whose text to read"`
}

// itemArgs is the input of the work_item tool.
type itemArgs struct {
	WorkID string `json:"work_id" jsonschema:"id of the work"`
	ItemID string `json:"item_id" jsonschema:"id of the item whose goal to read"`
}

// questionArgs is the input of the work_question tool.
type questionArgs struct {
	WorkID     string `json:"work_id" jsonschema:"id of the work"`
	QuestionID string `json:"question_id" jsonschema:"id of the question whose text to read"`
}

// resultArgs is the input of the work_result tool.
type resultArgs struct {
	WorkID             string `json:"work_id" jsonschema:"id of the work"`
	ExecutionRequestID string `json:"execution_request_id" jsonschema:"execution request whose result to read"`
}

// waitResultArgs is the input of the work_wait_result tool.
type waitResultArgs struct {
	WorkID             string `json:"work_id" jsonschema:"id of the work"`
	ExecutionRequestID string `json:"execution_request_id" jsonschema:"execution request whose result to read"`
	TimeoutMS          int    `json:"timeout_ms" jsonschema:"bounded wait in milliseconds, from 1 to 300000"`
}

// waitResultTimeout is the retryable answer when a result has not appeared before the wait limit.
type waitResultTimeout struct {
	Status             string `json:"status"`
	Retryable          bool   `json:"retryable"`
	WorkID             string `json:"work_id"`
	ExecutionRequestID string `json:"execution_request_id"`
	TimeoutMS          int    `json:"timeout_ms"`
}

// historyArgs is the input of the work_history tool: one page of the full history of an item.
type historyArgs struct {
	WorkID string `json:"work_id" jsonschema:"id of the work"`
	ItemID string `json:"item_id" jsonschema:"id of the item whose history to read"`
	Kind   string `json:"kind" jsonschema:"list to read: attempts, questions or dependencies"`
	After  string `json:"after,omitempty" jsonschema:"cursor: the next_after of the previous page; empty starts at the first entry"`
	Limit  int    `json:"limit,omitempty" jsonschema:"entries per page, 1 to 500; 0 means 200"`
}

// rebindArgs is the input of the work_rebind tool.
type rebindArgs struct {
	WorkID    string `json:"work_id" jsonschema:"id of the work to move to this computer"`
	CommandID string `json:"command_id,omitempty" jsonschema:"command id; generated when empty and returned in the result. A retry after a failed call must pass it back"`
}

// listArgs is the input of the work_list tool, which takes no arguments.
type listArgs struct{}

// commandResult is the structured result of the register and command tools. CommandID is the command id the
// call used; it is set on every such result, success or failure, so that a retry can pass it back. Answer is
// the answer of the work core, and Failure is set instead when the work core gave no answer.
type commandResult struct {
	CommandID string           `json:"command_id" jsonschema:"command id the call used; pass it again as command_id to retry the same command"`
	Answer    *workv1.Response `json:"answer,omitempty" jsonschema:"answer of the work core; absent when it gave none"`
	Failure   string           `json:"failure,omitempty" jsonschema:"why the work core gave no answer; absent otherwise"`
}

// tools holds the caller and the command id generator the tool handlers use.
type tools struct {
	caller Caller
	ids    ports.IDGenerator
}

const (
	maxResultWait     = 5 * time.Minute
	maxResultWaitMS   = int(maxResultWait / time.Millisecond)
	initialResultPoll = time.Second
	maxResultPoll     = 5 * time.Second
)

// New returns the MCP server with the work tools. Every tool sends its request to caller and never opens
// the database; ids generates the command id of a call that names none.
func New(caller Caller, ids ports.IDGenerator) *mcp.Server {
	t := &tools{caller: caller, ids: ids}
	srv := mcp.NewServer(&mcp.Implementation{Name: "breans-work", Version: "1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "work_register", Description: "Register a work with its owner, participants, representative and limits. Returns the command_id it used, the receipt and the touched items (none). A retry after a failed call must pass that command_id back as command_id."}, t.register)
	mcp.AddTool(srv, &mcp.Tool{Name: "work_rebind", Description: "Move a work bound to another computer to this computer, as the owner's explicit action. Needs the work core started with --executor=core. Returns the command_id it used and the receipt. A retry after a failed call must pass that command_id back as command_id; a repeated command_id returns the receipt of the first move."}, t.rebind)
	mcp.AddTool(srv, &mcp.Tool{Name: "work_command", Description: "Apply one command of a work. op is one of: " + strings.Join(commandOps(), ", ") + ". Every result carries the command_id it used and the touched items: the items the command named, not the whole state. A retry after a failed or unanswered call must pass that command_id back as command_id; a repeated command_id returns its first receipt."}, t.command)
	mcp.AddTool(srv, &mcp.Tool{Name: "work_state", Description: "Read one page of the state of a work: its configuration, its counts, its items with the newest attempts and questions of each, and next_after, the cursor of the next page (empty on the last page). The state holds no texts; each text is replaced by its length in bytes. Each item lists only its newest attempts and questions; read every one with work_history."}, t.state)
	mcp.AddTool(srv, &mcp.Tool{Name: "work_messages", Description: "Read one page of the kept messages of a work in the order of their seq, with next_after as the cursor of the next page. The messages hold no texts; read one with work_message."}, t.messages)
	mcp.AddTool(srv, &mcp.Tool{Name: "work_message", Description: "Read the text of one kept message of a work by its message_id."}, t.message)
	mcp.AddTool(srv, &mcp.Tool{Name: "work_item", Description: "Read the goal text of one item of a work by its item_id."}, t.item)
	mcp.AddTool(srv, &mcp.Tool{Name: "work_question", Description: "Read the text of one question of a work by its question_id."}, t.question)
	mcp.AddTool(srv, &mcp.Tool{Name: "work_result", Description: "Read the text and the evidence of the result of one execution request by its execution_request_id."}, t.result)
	mcp.AddTool(srv, &mcp.Tool{Name: "work_wait_result", Description: "Wait up to timeout_ms (1 to 300000) for the result of one execution request. Returns the same result as work_result when ready; on timeout returns status=timeout and retryable=true. The wait checks the owner work core once immediately, then polls with a bounded backoff. The caller can cancel the MCP request at any time."}, t.waitResult)
	mcp.AddTool(srv, &mcp.Tool{Name: "work_history", Description: "Read one page of the full history of one item: its attempts (execution_request_id, outcome and result lengths), its questions, or its dependency ids, in stored order. kind names the list; next_after is the cursor of the next page and is empty on the last page. Unlike work_state, which lists only the newest entries, this reads every entry."}, t.history)
	mcp.AddTool(srv, &mcp.Tool{Name: "work_list", Description: "List the ids of the registered works."}, t.list)
	return srv
}

// register sends the register_work operation with the configuration the arguments name.
func (t *tools) register(ctx context.Context, _ *mcp.CallToolRequest, args registerArgs) (*mcp.CallToolResult, any, error) {
	cmdID, err := t.commandID(args.CommandID)
	if err != nil {
		return resultOf(commandResult{Failure: "the command id could not be generated"}, true), nil, nil
	}
	cfg := workv1.WorkConfig{
		ID:                args.WorkID,
		OwnerID:           args.OwnerID,
		RepresentativeID:  args.RepresentativeID,
		ConfigRevision:    args.ConfigRevision,
		LocalOnly:         args.LocalOnly,
		LocalCooperatorID: args.LocalCooperatorID,
		Limits:            workv1.Limits{MaxParallelPerParticipant: args.MaxParallelPerParticipant, MaxAttempts: args.MaxAttempts},
	}
	for _, p := range args.Participants {
		cfg.Participants = append(cfg.Participants, workv1.Participant{ID: p.ID, AgentID: p.AgentID, Roles: p.Roles, DefaultRole: p.DefaultRole})
	}
	payload, err := json.Marshal(cfg)
	if err != nil {
		return resultOf(commandResult{CommandID: cmdID, Failure: "the payload could not be encoded"}, true), nil, nil
	}
	return t.send(ctx, workv1.Request{Op: workv1.OpRegisterWork, WorkID: args.WorkID, CommandID: cmdID, Payload: payload})
}

// rebind sends the rebind operation: the owner's explicit move of the work to this computer. The operation is not a
// command of work_command, so it has its own tool, as register does.
func (t *tools) rebind(ctx context.Context, _ *mcp.CallToolRequest, args rebindArgs) (*mcp.CallToolResult, any, error) {
	cmdID, err := t.commandID(args.CommandID)
	if err != nil {
		return resultOf(commandResult{Failure: "the command id could not be generated"}, true), nil, nil
	}
	return t.send(ctx, workv1.Request{Op: workv1.OpRebind, WorkID: args.WorkID, CommandID: cmdID})
}

// command sends one command after it checks that its op is a command of the protocol. The check keeps the
// operations of the work core (register, load, works and the reads) out of this tool. The command id is
// generated before the check, so a refused op still returns the id.
func (t *tools) command(ctx context.Context, _ *mcp.CallToolRequest, args commandArgs) (*mcp.CallToolResult, any, error) {
	cmdID, err := t.commandID(args.CommandID)
	if err != nil {
		return resultOf(commandResult{Failure: "the command id could not be generated"}, true), nil, nil
	}
	if !slices.Contains(commandOps(), args.Op) {
		return resultOf(commandResult{CommandID: cmdID, Failure: "op is not a command of the work; use one of: " + strings.Join(commandOps(), ", ")}, true), nil, nil
	}
	var payload json.RawMessage
	if args.Payload != nil {
		raw, err := json.Marshal(args.Payload)
		if err != nil {
			return resultOf(commandResult{CommandID: cmdID, Failure: "the payload could not be encoded"}, true), nil, nil
		}
		payload = raw
	}
	return t.send(ctx, workv1.Request{Op: args.Op, WorkID: args.WorkID, CommandID: cmdID, Actor: args.Actor, Payload: payload})
}

// state sends the load operation with the page cursor and limit the arguments name.
func (t *tools) state(ctx context.Context, _ *mcp.CallToolRequest, args stateArgs) (*mcp.CallToolResult, any, error) {
	payload, err := pageRaw(args.After, args.Limit)
	if err != nil {
		return toolError("the page request could not be encoded"), nil, nil
	}
	return t.read(ctx, workv1.Request{Op: workv1.OpLoad, WorkID: args.WorkID, Payload: payload})
}

// messages sends the messages operation with the page cursor and limit the arguments name.
func (t *tools) messages(ctx context.Context, _ *mcp.CallToolRequest, args messagesArgs) (*mcp.CallToolResult, any, error) {
	payload, err := pageRaw(args.After, args.Limit)
	if err != nil {
		return toolError("the page request could not be encoded"), nil, nil
	}
	return t.read(ctx, workv1.Request{Op: workv1.OpMessages, WorkID: args.WorkID, Payload: payload})
}

// message sends the message operation for the message id the arguments name.
func (t *tools) message(ctx context.Context, _ *mcp.CallToolRequest, args messageArgs) (*mcp.CallToolResult, any, error) {
	return t.readWith(ctx, workv1.OpMessage, args.WorkID, map[string]string{"message_id": args.MessageID})
}

// item sends the item operation for the item id the arguments name.
func (t *tools) item(ctx context.Context, _ *mcp.CallToolRequest, args itemArgs) (*mcp.CallToolResult, any, error) {
	return t.readWith(ctx, workv1.OpItem, args.WorkID, map[string]string{"item_id": args.ItemID})
}

// question sends the question operation for the question id the arguments name.
func (t *tools) question(ctx context.Context, _ *mcp.CallToolRequest, args questionArgs) (*mcp.CallToolResult, any, error) {
	return t.readWith(ctx, workv1.OpQuestion, args.WorkID, map[string]string{"question_id": args.QuestionID})
}

// result sends the result operation for the execution request the arguments name.
func (t *tools) result(ctx context.Context, _ *mcp.CallToolRequest, args resultArgs) (*mcp.CallToolResult, any, error) {
	return t.read(ctx, resultRequest(args.WorkID, args.ExecutionRequestID))
}

// waitResult reads the known result immediately, then checks the same result operation at bounded intervals until
// it appears, the requested limit expires, or the MCP request is canceled. Only a not_found response means “not yet”;
// all other work-core responses and transport failures retain the work_result error behavior.
func (t *tools) waitResult(ctx context.Context, _ *mcp.CallToolRequest, args waitResultArgs) (*mcp.CallToolResult, any, error) {
	if args.TimeoutMS < 1 || args.TimeoutMS > maxResultWaitMS {
		return toolError("timeout_ms must be between 1 and 300000"), nil, nil
	}

	req := resultRequest(args.WorkID, args.ExecutionRequestID)
	waitDeadline := time.Now().Add(time.Duration(args.TimeoutMS) * time.Millisecond)
	waitCtx, cancel := context.WithDeadline(ctx, waitDeadline)
	defer cancel()
	interval := initialResultPoll
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if waitDeadlineElapsed(waitDeadline, time.Now()) {
			return timeoutResult(args), nil, nil
		}
		resp, err := t.caller.Do(waitCtx, req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			if waitDeadlineElapsed(waitDeadline, time.Now()) {
				return timeoutResult(args), nil, nil
			}
			return toolError(unreachableRead), nil, nil
		}
		if resp.Error == nil {
			if resp.Result == nil {
				return toolError("the work core returned no result"), nil, nil
			}
			return responseResult(resp)
		}
		if resp.Error.Code != workv1.CodeNotFound {
			return responseResult(resp)
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if waitDeadlineElapsed(waitDeadline, time.Now()) {
			return timeoutResult(args), nil, nil
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, nil, ctx.Err()
		case <-waitCtx.Done():
			timer.Stop()
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			return timeoutResult(args), nil, nil
		case <-timer.C:
		}
		interval *= 2
		if interval > maxResultPoll {
			interval = maxResultPoll
		}
	}
}

// resultRequest builds the owner-socket read request shared by work_result and work_wait_result.
func resultRequest(workID, executionRequestID string) workv1.Request {
	payload, _ := json.Marshal(map[string]string{"execution_request_id": executionRequestID})
	return workv1.Request{V: workv1.Version, Op: workv1.OpResult, WorkID: workID, Payload: payload}
}

// waitDeadlineElapsed reports whether the absolute wait deadline has elapsed at now.
func waitDeadlineElapsed(deadline, now time.Time) bool {
	return !now.Before(deadline)
}

// timeoutResult returns a retryable JSON response that names the work result still being awaited.
func timeoutResult(args waitResultArgs) *mcp.CallToolResult {
	out := waitResultTimeout{
		Status:             "timeout",
		Retryable:          true,
		WorkID:             args.WorkID,
		ExecutionRequestID: args.ExecutionRequestID,
		TimeoutMS:          args.TimeoutMS,
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return toolError("the wait result could not be encoded")
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}, StructuredContent: out}
}

// history sends the history operation for the item, the list and the page cursor and limit the arguments name.
func (t *tools) history(ctx context.Context, _ *mcp.CallToolRequest, args historyArgs) (*mcp.CallToolResult, any, error) {
	payload, err := historyRaw(args.ItemID, args.Kind, args.After, args.Limit)
	if err != nil {
		return toolError("the page request could not be encoded"), nil, nil
	}
	return t.read(ctx, workv1.Request{Op: workv1.OpHistory, WorkID: args.WorkID, Payload: payload})
}

// list sends the works operation.
func (t *tools) list(ctx context.Context, _ *mcp.CallToolRequest, _ listArgs) (*mcp.CallToolResult, any, error) {
	return t.read(ctx, workv1.Request{Op: workv1.OpWorks})
}

// readWith sends a read operation whose payload is one id field, and returns the answer as its text.
func (t *tools) readWith(ctx context.Context, op, workID string, fields map[string]string) (*mcp.CallToolResult, any, error) {
	payload, err := json.Marshal(fields)
	if err != nil {
		return toolError("the payload could not be encoded"), nil, nil
	}
	return t.read(ctx, workv1.Request{Op: op, WorkID: workID, Payload: payload})
}

// pageRaw returns the payload of a page request: the cursor when it is not empty, and the limit when it is not
// zero. The work core checks both.
func pageRaw(after string, limit int) (json.RawMessage, error) {
	page := map[string]any{}
	if after != "" {
		page["after"] = after
	}
	if limit != 0 {
		page["limit"] = limit
	}
	return json.Marshal(page)
}

// historyRaw returns the payload of a history request: the item and the list, the cursor when it is not empty, and
// the limit when it is not zero. The work core checks all of them.
func historyRaw(itemID, kind, after string, limit int) (json.RawMessage, error) {
	payload := map[string]any{"item_id": itemID, "kind": kind}
	if after != "" {
		payload["after"] = after
	}
	if limit != 0 {
		payload["limit"] = limit
	}
	return json.Marshal(payload)
}

// commandID returns the given command id, or a generated one when the call names none.
func (t *tools) commandID(given string) (string, error) {
	if given != "" {
		return given, nil
	}
	return t.ids.NewID()
}

// send sends a register or command request. The structured content and the text of the result both carry the
// command id the request used, on success and on failure; a failure to answer is a tool error with its text.
func (t *tools) send(ctx context.Context, req workv1.Request) (*mcp.CallToolResult, any, error) {
	req.V = workv1.Version
	resp, err := t.caller.Do(ctx, req)
	if err != nil {
		return resultOf(commandResult{CommandID: req.CommandID, Failure: unreachableCommand}, true), nil, nil
	}
	return resultOf(commandResult{CommandID: req.CommandID, Answer: &resp}, resp.Error != nil), nil, nil
}

// read sends a read request and returns the answer as the tool text. A read has no command id.
func (t *tools) read(ctx context.Context, req workv1.Request) (*mcp.CallToolResult, any, error) {
	req.V = workv1.Version
	resp, err := t.caller.Do(ctx, req)
	if err != nil {
		return toolError(unreachableRead), nil, nil
	}
	return responseResult(resp)
}

// responseResult returns the work core response as the text and error state of a read tool.
func responseResult(resp workv1.Response) (*mcp.CallToolResult, any, error) {
	raw, err := json.Marshal(resp)
	if err != nil {
		return toolError("the answer could not be encoded"), nil, nil
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}},
		IsError: resp.Error != nil,
	}, nil, nil
}

// resultOf returns the tool result of out: its structured content, and the same object as its text. The
// result is an error when isError is set.
func resultOf(out commandResult, isError bool) *mcp.CallToolResult {
	raw, err := json.Marshal(out)
	if err != nil {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "the answer could not be encoded; command_id: " + out.CommandID}}}
	}
	return &mcp.CallToolResult{
		IsError:           isError,
		Content:           []mcp.Content{&mcp.TextContent{Text: string(raw)}},
		StructuredContent: out,
	}
}

// toolError returns a failed tool result with a fixed text.
func toolError(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}
