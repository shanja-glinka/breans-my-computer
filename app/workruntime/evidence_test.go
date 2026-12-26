package workruntime

import (
	"context"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type evidenceToolExecutor struct{ next ToolRun }

func (e *evidenceToolExecutor) Run(context.Context, string, workrole.Tool, map[string]string, time.Duration) (ToolRun, error) {
	return e.next, nil
}

func TestRoleToolEvidenceUsesTheArgumentsRecordedForEachRun(t *testing.T) {
	rig := newTelegramGateRig(t)
	rig.store.state.Items[0].Generation, rig.store.state.Attempts[0].Generation = 1, 1
	tool := workrole.Tool{
		Name: "publish", Command: "/bin/echo {target}", ChangesState: true,
		Arguments: []workrole.ToolArgument{{Name: "target", Required: true}},
	}
	if err := rig.tools.ReplaceRoleTools(t.Context(), "work", map[string][]workrole.Tool{"assistant": {tool}}); err != nil {
		t.Fatal(err)
	}
	rig.tools.owners["work"] = "owner"
	exec := &evidenceToolExecutor{}
	rig.uc.exec, rig.uc.home = exec, t.TempDir()
	binding := telegramGateBinding()
	for _, step := range []struct {
		target string
		run    ToolRun
		want   work.ExternalAction
	}{
		{"first", ToolRun{ExitCode: 1}, work.ExternalCommand},
		{"second", ToolRun{}, work.ExternalCommand},
		{"first", ToolRun{}, ""},
		{"first", ToolRun{StopUnproven: true}, work.ExternalCommand},
		{"first", ToolRun{}, work.ExternalCommand},
	} {
		exec.next = step.run
		call := workskillv1.ToolCall{Name: tool.Name, Arguments: map[string]string{"target": step.target}}
		out, err := rig.uc.Call(t.Context(), binding, call)
		if err != nil || out.Status != workskillv1.StatusApplied {
			t.Fatalf("run with target %q: %+v, %v", step.target, out, err)
		}
		facts := workstate.AttemptEvidence(rig.store.state, binding.Ref.ExecutionRequestID, workstate.WorkFolder{}, rig.tools.calls, nil, true)
		if facts.UnfinishedAction != step.want {
			t.Fatalf("run with target %q and result %+v: unfinished action %q, want %q", step.target, step.run, facts.UnfinishedAction, step.want)
		}
	}
}

func TestOnlyWhatTheComputerKnowsIsInternal(t *testing.T) {
	foreign, own := true, false
	for _, c := range []struct {
		command  string
		foreign  *bool
		changes  bool
		external bool
	}{
		{"cat notes.txt", &own, false, false},
		{"cat notes.txt", &foreign, false, true}, // the word of another author proves nothing
		{"cat notes.txt", nil, false, true},
		{"workcore project run dev", &own, true, false},
		{"workcore project run dev", &foreign, true, true},
		{"workcore doc create", &own, true, false},
		{"workcore meeting join", &own, true, true},
		{"git commit -m {message}", &own, true, false},
		{"git -c core.hooksPath=/dev/null commit -m {message}", &own, true, false},
		{"git -c core.sshCommand=evil commit -m {message}", &own, true, true},
		{"git -c core.hooksPath=/dev/null push -u origin HEAD", &own, true, true},
		{"git push origin HEAD", &own, true, true},
		{"npm publish", &own, true, true},
	} {
		tool := workstate.StoredTool{Foreign: c.foreign, Tool: workrole.Tool{Name: "t", Command: c.command, ChangesState: c.changes}}
		if got := externalTool(nil, tool); got != c.external {
			t.Errorf("%q, foreign %v, changes %v: external %v", c.command, c.foreign, c.changes, got)
		}
	}
}

func TestEvidenceNamesTheActionWithoutAKnownEndFirst(t *testing.T) {
	call := func(tool, digest, outcome string, external bool) workstate.ToolCall {
		return workstate.ToolCall{ExecutionRequestID: "e", ToolName: tool, Digest: digest, Outcome: outcome, External: external}
	}
	tools := []workstate.StoredTool{{Digest: "push", Tool: workrole.Tool{Command: "git -c core.hooksPath=/dev/null push -u origin HEAD"}}}
	for name, c := range map[string]struct {
		calls      []workstate.ToolCall
		done       int
		unfinished work.ExternalAction
	}{
		"internal":  {calls: []workstate.ToolCall{call("t", "x", "started", false), {ExecutionRequestID: "other", Outcome: "started", External: true}}},
		"never ran": {calls: []workstate.ToolCall{call("t", "x", "refused", true), call("t", "x", "not_started", true), call("t", "x", "check_failed", true)}},
		"done":      {calls: []workstate.ToolCall{call("t", "push", "ok", true)}, done: 1},
		"started":   {calls: []workstate.ToolCall{call("t", "x", "ok", true), call("t", "push", "started", true)}, done: 1, unfinished: work.ExternalGitHubPush},
		"timed out": {calls: []workstate.ToolCall{call("t", "x", "timed_out", true)}, unfinished: work.ExternalCommand},
		"telegram sent": {calls: []workstate.ToolCall{
			call("telegram_send", "g", "telegram_authorized", true), call("telegram_send", "g", "telegram_confirmed:7", false),
		}, done: 1},
		"telegram refused": {calls: []workstate.ToolCall{
			call("telegram_send", "g", "telegram_authorized", true), call("telegram_send", "g", "telegram_failed", false),
		}},
		"telegram lost": {calls: []workstate.ToolCall{call("telegram_send", "g", "telegram_authorized", true)}, unfinished: work.ExternalTelegram},
	} {
		facts := workstate.AttemptEvidence(work.State{}, "e", workstate.WorkFolder{}, c.calls, tools, true)
		if len(facts.CompletedActions) != c.done || facts.UnfinishedAction != c.unfinished {
			t.Errorf("%s: %+v", name, facts)
		}
	}
}

func TestAnUnknownOutcomeWaitsFiveMinutesAwake(t *testing.T) {
	clock := &stepClock{now: time.Unix(1_750_000_000, 0)}
	grace := newUnknownGrace(clock)
	unknown := workstate.ExecutionReport{ExecutionRequestID: "e", Status: workstate.ExecutionUnknownEffect, Reason: "outcome_unknown"}
	if !grace.waits(unknown, false) {
		t.Fatal("the first word is recorded at once")
	}
	clock.now = clock.now.Add(8 * time.Hour) // the computer slept
	if !grace.waits(unknown, false) {
		t.Fatal("a night of sleep counted as silence")
	}
	looks := 0
	for ; grace.waits(unknown, false); looks++ {
		clock.now = clock.now.Add(5 * time.Second)
		if looks > 100 {
			t.Fatal("the wait never ends")
		}
	}
	if looks < 57 || looks > 60 {
		t.Fatalf("the wait ended after %d looks of 5 seconds", looks)
	}
	if !grace.waits(unknown, false) || grace.waits(workstate.ExecutionReport{ExecutionRequestID: "e", Status: workstate.ExecutionRunning}, false) || len(grace.runs) != 0 {
		t.Fatal("a live run keeps its count")
	}
	if grace.waits(unknown, true) || grace.waits(workstate.ExecutionReport{ExecutionRequestID: "e", Status: workstate.ExecutionUnknownEffect, Reason: reasonLostRequest}, false) {
		t.Fatal("a stop and a lost request wait for nothing")
	}
}

func TestRoleToolCannotRepeatAnUnconfirmedAction(t *testing.T) {
	rig := newTelegramGateRig(t)
	s := &rig.store.state
	s.Work.RepresentativeID = "agent"
	s.Items[0].Generation, s.Attempts[0].Generation = 2, 2
	s.Attempts = append([]work.Attempt{{
		ID: "previous", Generation: 1, ItemID: "assignment", ParticipantID: "agent", Outcome: work.OutcomeFailed,
		FailureReason: "external_unconfirmed:github_push",
	}}, s.Attempts...)
	s.Questions = []work.Question{{ID: "interrupted-previous", ItemID: "assignment", AskedBy: "agent", AnswerMessageID: "reply", ServiceAction: work.ServiceInterruptedAction}}
	tool := workrole.Tool{Name: "publish", Command: "git -c core.hooksPath=/dev/null push origin main", ChangesState: true}
	if err := rig.tools.ReplaceRoleTools(t.Context(), "work", map[string][]workrole.Tool{"assistant": {tool}}); err != nil {
		t.Fatal(err)
	}
	rig.tools.owners["work"] = "owner"
	rig.uc.exec, rig.uc.home = &evidenceToolExecutor{}, t.TempDir()
	out, err := rig.uc.Call(t.Context(), telegramGateBinding(), workskillv1.ToolCall{Name: tool.Name})
	if err != nil || out.Code != workskillv1.CodeToolRefused || len(rig.tools.calls) != 1 || rig.tools.calls[0].Outcome != toolOutcomeNotStarted {
		t.Fatalf("the action was not stopped before execution: %+v, %v, %+v", out, err, rig.tools.calls)
	}
	if !s.ActionPending("part", work.ExternalGitHubPush) || s.ActionPending("other", work.ExternalGitHubPush) {
		t.Fatal("the restriction must follow the assignment")
	}
}
