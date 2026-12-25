//go:build liveproject

package projecttrial

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workparticipantmcp"
)

type liveMCPTrace struct {
	mu      sync.Mutex
	used    bool
	pending string
	verdict string
	refused []string
}

// A native read can persist acceptance coverage, and a fixture read or
// check can supply evidence for the verdict. Once a launcher starts any of
// these calls, a different launcher must not inherit the same turn.
func (tr *liveMCPTrace) admit(ctx context.Context) bool {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	tr.used = true
	return true
}

func (tr *liveMCPTrace) usedTurn() bool {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.used
}

func (tr *liveMCPTrace) record(call orchestration.WorkParticipantCall, reply workskillv1.Response) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var args struct{ Action workbridgev1.Action }
	if call.Operation == workskillv1.OperationPrepare {
		_ = json.Unmarshal(call.Args, &args)
	}
	action := liveActionKind(args.Action.Action)
	if reply.Status == workskillv1.StatusRefused {
		refusal := call.Operation + ":" + reply.Code
		if call.Operation == workskillv1.OperationPrepare {
			refusal += ":" + action
			if reply.Code == "invalid_action" {
				refusal += ":" + liveActionRefusal(action, reply.Message)
			}
		}
		tr.refused = append(tr.refused, refusal)
	}
	if call.Operation == workskillv1.OperationCancel && reply.Status == workskillv1.StatusApplied {
		tr.pending, tr.verdict = "", ""
	}
	if call.Operation == workskillv1.OperationPrepare && reply.Status == workskillv1.StatusPending {
		tr.pending, tr.verdict = action, args.Action.Verdict
	}
}

func liveActionKind(action string) string {
	switch action {
	case workbridgev1.ActionSubmit, workbridgev1.ActionDelegate, workbridgev1.ActionAcceptPart,
		workbridgev1.ActionReviewVerdict, workbridgev1.ActionStatus, workbridgev1.ActionWait,
		workbridgev1.ActionAssign, workbridgev1.ActionContinue, workbridgev1.ActionAsk,
		workbridgev1.ActionAnswer, workbridgev1.ActionObstacle, workbridgev1.ActionAcceptRequest:
		return action
	default:
		return "other"
	}
}

func liveActionRefusal(action, message string) string {
	detail := strings.TrimPrefix(message, "workruntime: invalid action output: ")
	for _, field := range []string{"text", "basis", "parts", "part", "verdict", "condition", "question", "assignments", "request"} {
		if detail == "a "+action+" action has no "+field {
			return "missing_" + field
		}
	}
	switch {
	case strings.Contains(detail, "which is not a part listed before it"):
		return "forward_part_dependency"
	case strings.Contains(detail, " action is not in schema "):
		return "action_not_in_schema"
	case strings.HasPrefix(detail, "an evidence value is longer than "):
		return "invalid_evidence_size_or_text"
	case strings.HasPrefix(detail, "a status is longer than "):
		return "oversized_status"
	default:
		return "other_validation"
	}
}

func (tr *liveMCPTrace) staged() string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.pending
}

// Skills receives calls bound to one already-open participant session.
type Skills interface {
	Call(context.Context, workskillv1.Binding, workskillv1.Call) (workskillv1.Response, error)
	Close(context.Context, workskillv1.Binding) error
}

// Turn identifies the role and the specific task attempt in diagnostic output and evidence.
type Turn struct{ Role, Attempt, Item, Kind, Schema string }

// RunNative binds an already-open Work attempt to the native MCP transport for one turn.
func RunNative(ctx context.Context, t *testing.T, launch Launcher, skills Skills, binding workskillv1.Binding, fixture *Fixture, turn Turn, input Input) (Use, Outcome, string) {
	t.Helper()
	var trace liveMCPTrace
	var use Use
	newSession := func(sessionCtx context.Context) (orchestration.WorkParticipantToolSession, error) {
		return (workparticipantmcp.Factory{}).StartWithOptions(sessionCtx, func(ctx context.Context, call orchestration.WorkParticipantCall) (orchestration.WorkParticipantResponse, error) {
			if !trace.admit(sessionCtx) {
				return orchestration.WorkParticipantResponse{}, context.Canceled
			}
			reply, err := skills.Call(ctx, binding, workskillv1.Call{RequestID: call.RequestID, Operation: call.Operation, Args: call.Args})
			if err == nil {
				trace.record(call, reply)
			}
			return orchestration.WorkParticipantResponse{
				RequestID: reply.RequestID, ReceiptID: reply.ReceiptID, Status: string(reply.Status),
				Effect: string(reply.Effect), Code: reply.Code, Message: reply.Message,
				Field: reply.Field, TargetID: reply.TargetID, Recovery: reply.Recovery, Data: reply.Data,
			}, err
		}, func(ctx context.Context, call orchestration.WorkRoleToolCall) (orchestration.WorkParticipantResponse, error) {
			if !trace.admit(sessionCtx) {
				return orchestration.WorkParticipantResponse{}, context.Canceled
			}
			return fixture.Call(ctx, turn.Role, turn.Attempt, &use, call)
		}, orchestration.WorkToolOptions{
			Decisions: turn.Schema == workbridgev1.SchemaCoop3 || turn.Schema == workbridgev1.SchemaCoop4,
			Handoff:   turn.Schema == workbridgev1.SchemaV3 || turn.Schema == workbridgev1.SchemaCoop4,
		})
	}
	run := launch(ctx, t, turn.Role, newSession, input, trace.usedTurn)
	if err := skills.Close(ctx, binding); err != nil {
		t.Fatal(err)
	}
	staged := trace.staged()
	trace.mu.Lock()
	refusals := slices.Clone(trace.refused)
	approved := trace.verdict == "approved"
	trace.mu.Unlock()
	fixture.mu.Lock()
	observed := use
	fixture.mu.Unlock()
	observed.Approved = approved
	t.Logf("attempt=%s item=%s item_kind=%s model_role=%s staged=%s native_refusals=%v checked=%t changed=%t", turn.Attempt, turn.Item, turn.Kind, turn.Role, staged, refusals, observed.Check.Passed, observed.Wrote)

	return observed, run, staged
}
