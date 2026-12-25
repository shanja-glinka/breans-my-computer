package workruntime

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The checks of the result of a role (IMPL-070, D-134). A tool of a role that is marked as a check of its result
// (workrole.Tool.ChecksResult) is run by the work core of the owner's computer itself, without arguments, every time an agent
// of the role hands in a result (work_prepare with the action submit), before the result is staged and so before any review.
// A check that fails returns the hand-in to the agent with what the program printed; after [MaxCheckReturns] returns in one
// attempt the result is taken with the failure stated in its evidence, so the review and the owner see a fact and the work
// never hangs on a check that cannot pass. A check that passed is stated in the evidence too: the reviewer is told by the
// computer, not by the agent. A check the owner refused on the computer does not run, and the evidence says so (D-137).
// For verified external project delivery, any unresolved or failed check keeps the success claim unstaged. The verifier may report
// a blocker or submit a repair plan.

// MaxCheckReturns is how many times in one attempt a failing check returns the hand-in to the agent.
const MaxCheckReturns = 2

// CodeChecksFailed is the refusal of a hand-in whose check failed.
const CodeChecksFailed = "checks_failed"

// The outcomes the record of a run of a check keeps, apart from the outcomes of the calls of an agent.
const (
	checkOutcomeOK         = "check_ok"
	checkOutcomeFailed     = "check_failed"
	checkOutcomeTimedOut   = "check_timed_out"
	checkOutcomeNotStarted = "check_not_started"
	checkOutcomeRefused    = "check_refused"
)

const (
	// maxCheckOutputToAgent bounds the output of a failed check in the refusal the agent reads.
	maxCheckOutputToAgent = 3000
	// maxCheckOutputInEvidence bounds the output of a failed check in the evidence of a result taken with the failure.
	maxCheckOutputInEvidence = 400
)

// ResultChecks runs the checks of the result of the role of an attempt.
type ResultChecks struct {
	tools     workstate.RoleToolStore
	folders   folderReader
	exec      ToolExecutor
	clock     ports.Clock
	home      string
	workspace *Workspace
	delivery  ProjectDeliverySource
}

// NewResultChecks wires the checks to the store of the tools, the folders of the works, the executor and the clock; home is
// the directory a check runs in for a work without a folder.
func NewResultChecks(tools workstate.RoleToolStore, folders folderReader, exec ToolExecutor, clock ports.Clock, home string) *ResultChecks {
	return &ResultChecks{tools: tools, folders: folders, exec: exec, clock: clock, home: home}
}

// WithProjectWorkspace gives checks the same attempt workspace as the participant who hands in the result.
func (c *ResultChecks) WithProjectWorkspace(workspace *Workspace) *ResultChecks {
	c.workspace = workspace
	return c
}

// WithProjectDelivery gives the computer its read-only source of signed delivery observations.
func (c *ResultChecks) WithProjectDelivery(source ProjectDeliverySource) *ResultChecks {
	c.delivery = source
	return c
}

// checkVerdict is what the checks say about one hand-in: it is returned to the agent with Message, or it is taken with Evidence
// added to the evidence of the result. A nil verdict means the role has no check.
type checkVerdict struct {
	Refuse   bool
	Message  string
	Evidence []string
	Delivery *work.ProjectDeliveryProof
}

// run runs the checks of role for the attempt executionRequestID of the work of st, one after another within one time limit.
// An error is a failure of this program's own store; the hand-in is then not judged at all.
func (c *ResultChecks) run(ctx context.Context, st work.State, binding workskillv1.Binding, role string) (*checkVerdict, error) {
	return c.runForDelivery(ctx, st, binding, role, "")
}

func (c *ResultChecks) runForDelivery(ctx context.Context, st work.State, binding workskillv1.Binding, role, target string) (*checkVerdict, error) {
	verdict := &checkVerdict{}
	if target != "" {
		proof, reason := c.proveDelivery(ctx, binding, st.Project.DeliveryMonitor, target)
		if proof == nil {
			return deliveryRefusal(reason), nil
		}
		if !st.Project.AcceptsDeliveryProof(proof) {
			return deliveryRefusal("a newer receipt for the same delivery is already recorded"), nil
		}
		verdict.Delivery = proof
	}
	if c == nil || c.tools == nil || c.exec == nil || role == "" {
		if verdict.Delivery != nil {
			return verdict, nil
		}
		return nil, nil
	}
	workID := st.Work.ID
	executionRequestID := binding.Ref.ExecutionRequestID
	stored, err := c.tools.RoleTools(ctx, workID, role)
	if err != nil {
		return nil, err
	}
	var checks []workstate.StoredTool
	for _, t := range stored {
		if !t.Tool.ChecksResult {
			continue
		}
		if st.Project != nil && st.Project.Delivery != "" && t.Tool.Name == projectDeliveryTool {
			continue
		}
		checks = append(checks, t)
	}
	if len(checks) == 0 {
		if verdict.Delivery != nil {
			return verdict, nil
		}
		return nil, nil
	}
	calls, err := c.tools.ToolCalls(ctx, workID)
	if err != nil {
		return nil, err
	}
	returned := map[string]int{}
	for _, call := range calls {
		if call.ExecutionRequestID == executionRequestID && (call.Outcome == checkOutcomeFailed || call.Outcome == checkOutcomeTimedOut) {
			returned[call.ToolName]++
		}
	}
	// A check verifies a result: it reads the work folder and never writes it (D-179 item 3), and it reads no wider than the
	// participant who hands the result in may.
	dir, place, err := c.checkPlace(ctx, st, binding)
	if err != nil {
		if target != "" {
			return deliveryRefusal("the integrated project checkout is unavailable"), nil
		}
		return nil, err
	}
	deadline := c.clock.Now().Add(ToolRunTimeout)
	record := func(t workstate.StoredTool, outcome string) error {
		return c.tools.RecordToolCall(ctx, workID, executionRequestID, role, t.Tool.Name, t.Digest, outcome, c.clock.Now().UnixMilli())
	}
	for _, t := range checks {
		name := t.Tool.Name
		skip := func(outcome, why string) error {
			if target != "" {
				verdict.Refuse = true
				verdict.Message = deliveryRefusal(name + " " + why).Message
			}
			verdict.Evidence = append(verdict.Evidence, fmt.Sprintf("Check not run by the computer: %s %s.", name, why))
			return record(t, outcome)
		}
		if t.OwnerID == "" || t.OwnerID != st.Work.OwnerID {
			if err := skip(checkOutcomeNotStarted, "is not held for the owner of this work on this computer"); err != nil {
				return nil, err
			}
			if verdict.Refuse {
				return verdict, nil
			}
			continue
		}
		decision, err := c.tools.ToolDecision(ctx, st.Work.OwnerID, t.Digest)
		if err != nil {
			return nil, err
		}
		switch {
		case decision != workstate.ToolAllowed:
			err = skip(checkOutcomeRefused, "was refused by the owner on the computer")
		case dir == "":
			err = skip(checkOutcomeNotStarted, "has no directory to run in")
		case !c.clock.Now().Before(deadline):
			err = skip(checkOutcomeNotStarted, "did not fit the time the computer gives the checks of one hand-in")
		default:
			var run ToolRun
			run, err = c.exec.Run(WithToolPlace(ctx, place), dir, t.Tool, nil, deadline.Sub(c.clock.Now()))
			if err != nil {
				err = skip(checkOutcomeNotStarted, "could not be started")
				break
			}
			if !run.TimedOut && run.ExitCode == 0 && (target == "" || deliveryRunSettled(run)) {
				verdict.Evidence = append(verdict.Evidence, fmt.Sprintf("Check run by the computer: %s passed (exit 0).", name))
				err = record(t, checkOutcomeOK)
				break
			}
			how, loud, outcome := fmt.Sprintf("failed (exit %d)", run.ExitCode), fmt.Sprintf("FAILED (exit %d)", run.ExitCode), checkOutcomeFailed
			if run.TimedOut {
				how, loud, outcome = "did not finish in its time", "DID NOT FINISH in its time", checkOutcomeTimedOut
			}
			if err = record(t, outcome); err != nil {
				break
			}
			if target != "" {
				return deliveryRefusal("the role result check " + name + " did not pass cleanly"), nil
			}
			if returned[name] < MaxCheckReturns {
				left := MaxCheckReturns - returned[name] - 1
				verdict.Refuse = true
				verdict.Message = fmt.Sprintf("The computer ran the check %s of your role on what you handed in, and it %s. Nothing is handed in yet. "+
					"Fix what the check reports and hand in again with work_prepare and a new request_id. Returns left before the result is taken with the failure stated: %d.\n--- the end of what the check printed ---\n%s",
					name, how, left, tailText(run.Output, maxCheckOutputToAgent))
				return verdict, nil
			}
			verdict.Evidence = append(verdict.Evidence, cutLine(fmt.Sprintf("Check run by the computer: %s %s after %d returns to the author; the result is handed in with the check failing. The end of its output: %s",
				name, loud, MaxCheckReturns, oneLine(tailText(run.Output, maxCheckOutputInEvidence))), work.MaxEvidenceBytes))
		}
		if err != nil {
			return nil, err
		}
		if verdict.Refuse {
			return verdict, nil
		}
	}
	return verdict, nil
}

func (c *ResultChecks) checkPlace(ctx context.Context, st work.State, binding workskillv1.Binding) (string, ToolPlace, error) {
	execution := binding.Ref.ExecutionRequestID
	mode := checkWorkspace(st, execution)
	for _, attempt := range st.Attempts {
		if attempt.ExecutionRequestID == execution {
			if key, _ := st.ProjectBox(attempt.ItemID); key != "" {
				box, err := c.workspace.projectFolder(ctx, binding, mode, false)
				return box.RealPath, ToolPlace{Folder: box.RealPath, Mode: box.Mode}, err
			}
			break
		}
	}
	dir, err := toolDirectory(ctx, c.folders, st.Work.ID, c.home)
	if err != nil {
		return "", ToolPlace{}, err
	}
	place, err := toolPlace(ctx, c.folders, st.Work.ID, mode)
	return dir, place, err
}

// checkWorkspace is the access to the work folder a check of the result of the attempt executionRequestID gets: the mode Core
// granted the participant for the role of the attempt, at most read; a participant without a known grant, an unknown mode and an
// attempt the state does not hold get none.
func checkWorkspace(st work.State, executionRequestID string) string {
	for _, attempt := range st.Attempts {
		if attempt.ExecutionRequestID != executionRequestID {
			continue
		}
		switch grantedWorkspace(st, attempt) {
		case workbridgev1.WorkspaceRead, workbridgev1.WorkspaceWrite:
			return workbridgev1.WorkspaceRead
		}
		return workbridgev1.WorkspaceNone
	}
	return workbridgev1.WorkspaceNone
}

// withCheckEvidence puts what the computer established first in the evidence of a result and keeps what the agent wrote
// after it, within the bound of the evidence of a result.
func withCheckEvidence(evidence, checks []string) []string {
	out := make([]string, 0, len(checks)+len(evidence))
	out = append(out, checks...)
	out = append(out, evidence...)
	if len(out) > work.MaxEvidenceItems {
		out = out[:work.MaxEvidenceItems]
	}
	return out
}

// submitForChecks returns the submission of a prepare call, if any.
func submitForChecks(call workskillv1.Call) (workbridgev1.Action, bool) {
	if call.Operation != workskillv1.OperationPrepare {
		return workbridgev1.Action{}, false
	}
	args, bad := decodeSkillArgs(call.Operation, call.Args)
	if bad != "" {
		return workbridgev1.Action{}, false
	}
	in, ok := args.(workskillv1.PrepareArgs)
	if !ok {
		return workbridgev1.Action{}, false
	}
	act, err := parseSkillAction(string(in.Action))
	return act, err == nil && act.Action == workbridgev1.ActionSubmit
}

// toolDirectory is where a tool of a role runs: the work folder, or home for a work that has none.
func toolDirectory(ctx context.Context, folders folderReader, workID, home string) (string, error) {
	if folders != nil {
		path, mode, found, err := folders.Folder(ctx, workID)
		if err != nil {
			return "", err
		}
		if found && path != "" && mode != workbridgev1.WorkspaceNone {
			return path, nil
		}
	}
	return home, nil
}

// tailText returns the last limit bytes of s on a rune boundary: the end of the output of a check is where it says what failed.
func tailText(s string, limit int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= limit {
		return s
	}
	cut := len(s) - limit
	for cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut++
	}
	return s[cut:]
}

// oneLine joins the lines of s with " / ".
func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' }), " / ")
}

// cutLine bounds s to limit bytes on a rune boundary.
func cutLine(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
