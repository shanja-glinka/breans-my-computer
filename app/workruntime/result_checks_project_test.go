package workruntime

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// projectExec answers with the exit codes it was given, one after another, and keeps the scope of every run.
type projectExec struct {
	codes  []int
	scopes []string
}

// Run answers with the next exit code.
func (e *projectExec) Run(ctx context.Context, _ string, _ workrole.Tool, _ map[string]string, _ time.Duration) (ToolRun, error) {
	basis, _ := MeetingBasisFrom(ctx)
	e.scopes = append(e.scopes, basis.Scope)
	code := e.codes[0]
	e.codes = e.codes[1:]
	return ToolRun{ExitCode: code, Output: "what the project said"}, nil
}

// A check of the project that still goes returns the hand-in and is none of its returns, one that could not run is stated as not run, and
// only a check that failed counts (F10). It runs for the Work, or the project would refuse it.
func TestACheckOfTheProjectThatGoesIsNoReturn(t *testing.T) {
	ctx := t.Context()
	tools := newMemTools()
	tools.owners["w1"] = "o1"
	check := workrole.Tool{Name: "project_check", Purpose: "Check the project.", WhenToUse: "At hand-in.", Command: "workcore project check", ChecksResult: true}
	if err := tools.ReplaceRoleTools(ctx, "w1", map[string][]workrole.Tool{"dev": {check}}); err != nil {
		t.Fatal(err)
	}
	exec := &projectExec{}
	checks := NewResultChecks(tools, nil, exec, noDecisionClock{}, "/work")
	hand := func(execution string, code int) *checkVerdict {
		t.Helper()
		exec.codes = append(exec.codes, code)
		verdict, err := checks.run(ctx, work.State{Work: work.Work{ID: "w1", OwnerID: "o1"}}, workskillv1.Binding{Ref: workskillv1.AttemptRef{WorkID: "w1", ExecutionRequestID: execution}}, "dev")
		if err != nil || verdict == nil {
			t.Fatalf("%+v %v", verdict, err)
		}
		return verdict
	}
	for range MaxCheckReturns + 2 {
		if v := hand("e1", projectjobs.ExitStillRuns); !v.Refuse || !strings.Contains(v.Message, "still runs") || !strings.Contains(v.Message, "what the project said") {
			t.Fatalf("a check that goes: %+v", v)
		}
	}
	for i := range MaxCheckReturns {
		if v := hand("e1", 1); !v.Refuse || strings.Contains(v.Message, "still runs") {
			t.Fatalf("failure %d after the waits: %+v", i+1, v)
		}
	}
	if v := hand("e1", 1); v.Refuse || !strings.Contains(strings.Join(v.Evidence, " "), "FAILED") {
		t.Fatalf("after the returns: %+v", v)
	}
	if v := hand("e2", projectjobs.ExitNothingRan); v.Refuse || !strings.HasPrefix(strings.Join(v.Evidence, " "), "Check not run by the computer: project_check ran nothing: what the project said") {
		t.Fatalf("nothing ran: %+v", v)
	}
	for range maxRunningReturns {
		if v := hand("e3", projectjobs.ExitStillRuns); !v.Refuse {
			t.Fatalf("%+v", v)
		}
	}
	if v := hand("e3", projectjobs.ExitStillRuns); v.Refuse || !strings.HasPrefix(strings.Join(v.Evidence, " "), "Check not run by the computer") {
		t.Fatalf("a check that never ends holds the work: %+v", v)
	}
	for _, scope := range exec.scopes {
		if scope != "work:w1" {
			t.Fatalf("the scope of a run: %q", scope)
		}
	}
}
