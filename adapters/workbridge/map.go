package workbridge

import (
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// isFinalCode reports whether an Orchestrator refusal with code will not change on a retry: the caller is not
// authenticated or not allowed, the request is malformed, the same execution request id carries another body,
// or the agent is disabled (AP-I01, D-64). A submit that meets one of them fails with its code as the reason.
func isFinalCode(code wire.Code) bool {
	switch code {
	case wire.CodeUnauthenticated, wire.CodeForbidden, wire.CodeNotApproved, wire.CodeInvalidRequest, wire.CodeIdempotencyConflict, wire.CodeAgentDisabled:
		return true
	}
	return false
}

// finalRefusal reports the code of a final refusal of the Orchestrator and true when err is one. A transport
// failure has an unknown outcome and is never final, and neither is any other error or code, such as a
// server error, a timeout, an unsupported contract or a resource that is not available yet.
func finalRefusal(err error) (wire.Code, bool) {
	if _, transport := errors.AsType[*machinehttp.UnavailableError](err); transport {
		return "", false
	}
	var we *wire.Error
	if !errors.As(err, &we) || !isFinalCode(we.Code) {
		return "", false
	}
	return we.Code, true
}

// reportOf maps the answer of Core about executionRequestID to the executor report. A status that the
// bridge does not know, or an answer for another execution request, is an error and not a report.
// Running is running for the runtime. Pending, waiting-computer and waiting-capability are not accepted yet,
// so they are reported as pending and never as running: a stop must not take an unaccepted request for a run.
// The reason of the answer is kept, so "capability_missing:<id>" of a waiting-capability answer stays visible.
func reportOf(executionRequestID string, rep workbridgev1.Report) (workstate.ExecutionReport, error) {
	if rep.ExecutionRequestID != executionRequestID {
		return workstate.ExecutionReport{}, fmt.Errorf("core answered execution request %q for %q", rep.ExecutionRequestID, executionRequestID)
	}
	out := workstate.ExecutionReport{ExecutionRequestID: executionRequestID, Reason: rep.Reason, RunID: rep.RunID}
	switch rep.Status {
	case workbridgev1.StatusRunning:
		out.Status = workstate.ExecutionRunning
	case workbridgev1.StatusPending, workbridgev1.StatusWaitingComputer, workbridgev1.StatusWaitingCapability:
		out.Status = workstate.ExecutionPending
	case workbridgev1.StatusSucceeded:
		out.Status = workstate.ExecutionSucceeded
		out.Result = rep.Result
		out.Continuation = rep.Continuation
		// A size that is not one (zero or below) is no measurement: the work core keeps its own estimate.
		out.ContextTokens = max(0, rep.ContextTokens)
		out.OutputTokens = max(0, rep.OutputTokens)
	case workbridgev1.StatusFailed:
		out.Status = workstate.ExecutionFailed
	case workbridgev1.StatusUnknownEffect:
		out.Status = workstate.ExecutionUnknownEffect
	case workbridgev1.StatusCancelled:
		out.Status = workstate.ExecutionCancelled
	case workbridgev1.StatusUnknownRequest:
		out.Status = workstate.ExecutionUnknownRequest
	default:
		return workstate.ExecutionReport{}, fmt.Errorf("core answered execution request %q with unknown status %q", executionRequestID, rep.Status)
	}
	return out, nil
}

// isWaiting reports whether status is an answer for a request Core holds and has not accepted yet: no computer
// (waiting_computer), or a computer without a capability the role requires (waiting_capability), or pending.
func isWaiting(status string) bool {
	switch status {
	case workbridgev1.StatusPending, workbridgev1.StatusWaitingComputer, workbridgev1.StatusWaitingCapability:
		return true
	}
	return false
}

// checkWorkspaceMode refuses a folder mode the contract does not know; empty means a work without a folder.
func checkWorkspaceMode(mode string) error {
	switch mode {
	case "", workbridgev1.WorkspaceNone, workbridgev1.WorkspaceRead, workbridgev1.WorkspaceWrite:
		return nil
	}
	return fmt.Errorf("workspace mode %q is not none, read or write", mode)
}

// checkRevision refuses a configuration revision that the contract cannot carry before any call is made: the
// revision is an opaque text of one to workbridgev1.MaxRevisionBytes bytes. The text itself is sent as it is.
func checkRevision(text string) error {
	if text == "" || len(text) > workbridgev1.MaxRevisionBytes {
		return fmt.Errorf("config revision of %d bytes is outside the contract bound of 1 to %d bytes", len(text), workbridgev1.MaxRevisionBytes)
	}
	return nil
}
