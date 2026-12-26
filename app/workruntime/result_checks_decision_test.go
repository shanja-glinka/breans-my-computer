package workruntime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// noDecisionClock is a clock that always says the same moment, so a check always fits its time limit.
type noDecisionClock struct{}

// Now returns a fixed moment.
func (noDecisionClock) Now() time.Time { return time.Unix(1_700_000_000, 0) }

// noDecisionExec counts the runs of the checks; every run passes.
type noDecisionExec struct{ runs int }

// Run counts the run and reports that the program exited with 0.
func (e *noDecisionExec) Run(context.Context, string, workrole.Tool, map[string]string, time.Duration) (ToolRun, error) {
	e.runs++
	return ToolRun{ExitCode: 0}, nil
}

func TestForeignResultCheckRecordsWhyItDidNotRun(t *testing.T) {
	ctx := t.Context()
	tools := newMemTools()
	tools.owners["w1"] = "o1"
	check := workrole.Tool{Name: "test_result", Purpose: "Test the result.", WhenToUse: "At hand-in.", Command: "/bin/true", ChecksResult: true}
	if err := tools.ReplaceRoleTools(ctx, "w1", map[string][]workrole.Tool{"dev": {check}}, workstate.RoleToolKey{RoleKey: "dev", Name: check.Name}); err != nil {
		t.Fatal(err)
	}
	exec := &noDecisionExec{}
	state := work.State{Work: work.Work{ID: "w1", OwnerID: "o1"}}
	binding := workskillv1.Binding{Ref: workskillv1.AttemptRef{ExecutionRequestID: "ex-1"}}
	for _, decision := range []string{workbridgev1.RoleCommandPending, workbridgev1.RoleCommandRefused, "offline"} {
		consent := commandConsentFunc(func(workbridgev1.RoleCommandBody) (workbridgev1.RoleCommandResponse, error) {
			if decision == "offline" {
				return workbridgev1.RoleCommandResponse{}, errors.New("offline")
			}
			return workbridgev1.RoleCommandResponse{Foreign: true, Decision: decision}, nil
		})
		checks := NewResultChecks(tools, nil, exec, noDecisionClock{}, "/work").WithRoleCommandConsent(consent)
		verdict, err := checks.run(ctx, state, binding, "dev")
		if err != nil || verdict == nil || verdict.Refuse || exec.runs != 0 || len(verdict.Evidence) != 1 ||
			!strings.HasPrefix(verdict.Evidence[0], "Check not run by the computer: test_result") {
			t.Fatalf("decision %q: verdict %+v, error %v, runs %d", decision, verdict, err, exec.runs)
		}
	}
	if len(tools.calls) != 3 || tools.calls[0].Outcome != checkOutcomeRefused || tools.calls[1].Outcome != checkOutcomeRefused || tools.calls[2].Outcome != checkOutcomeNotStarted {
		t.Fatalf("unexpected result check journal: %+v", tools.calls)
	}
}

// TestAResultCheckWithNoDecisionRunsOnTheComputer (D-137): a check of the result that the owner has not decided on runs on the
// computer and its pass is stated in the evidence; after the owner refuses it, the same check does not run.
func TestAResultCheckWithNoDecisionRunsOnTheComputer(t *testing.T) {
	ctx := context.Background()
	tools := newMemTools()
	check := workrole.Tool{Name: "check_done", Purpose: "Tell whether done.txt exists.", WhenToUse: "Before handing in.", Command: "/bin/true", ChecksResult: true}
	if err := tools.ReplaceRoleTools(ctx, "w1", map[string][]workrole.Tool{"dev": {check}}); err != nil {
		t.Fatal(err)
	}
	tools.owners["w1"] = "o1"
	exec := &noDecisionExec{}
	checks := NewResultChecks(tools, nil, exec, noDecisionClock{}, "/work")
	st := work.State{Work: work.Work{ID: "w1", OwnerID: "o1"}}

	binding := workskillv1.Binding{Ref: workskillv1.AttemptRef{ExecutionRequestID: "ex-1"}}
	verdict, err := checks.run(ctx, st, binding, "dev")
	if err != nil || verdict == nil {
		t.Fatalf("verdict %+v, err %v", verdict, err)
	}
	if exec.runs != 1 || len(verdict.Evidence) != 1 || verdict.Evidence[0] != "Check run by the computer: check_done passed (exit 0)." {
		t.Fatalf("runs %d, evidence %q", exec.runs, verdict.Evidence)
	}
	if calls, _ := tools.ToolCalls(ctx, "w1"); len(calls) != 1 || calls[0].Outcome != "check_ok" {
		t.Fatalf("recorded calls %+v", calls)
	}

	// A refusal stored by the owner stops the check, and the evidence says the owner refused it.
	if err := tools.DecideTool(ctx, "o1", check.Fingerprint(), false, 1); err != nil {
		t.Fatal(err)
	}
	binding.Ref.ExecutionRequestID = "ex-2"
	verdict, err = checks.run(ctx, st, binding, "dev")
	if err != nil || verdict == nil || exec.runs != 1 || len(verdict.Evidence) != 1 || verdict.Evidence[0] != "Check not run by the computer: check_done was refused by the owner on the computer." {
		t.Fatalf("refused: runs %d, verdict %+v, err %v", exec.runs, verdict, err)
	}
}
