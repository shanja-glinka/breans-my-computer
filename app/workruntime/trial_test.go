package workruntime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func trialFixture() work.TeamTrial {
	return work.TeamTrial{
		TrialOf: "11111111-1111-4111-8111-111111111111", TrialDraft: "22222222-2222-4222-8222-222222222222",
		TrialSource: "33333333-3333-4333-8333-333333333333", TrialAttempt: 1,
	}
}

func TestTeamTrialNeverFallsBackToAnOrdinaryCreation(t *testing.T) {
	t.Parallel()
	f := trialFixture()
	for _, folder := range []workbridgev1.ProjectFolder{
		{TrialDraft: f.TrialDraft},
		{TrialOf: f.TrialOf, TrialDraft: f.TrialDraft, TrialSource: f.TrialSource, TrialAttempt: f.TrialAttempt},
	} {
		c := newCreationRig(t, chatAssembly())
		cr := creationAttempt(1)
		cr.ProjectFolder = folder
		if result := c.run(t, cr); result.Outcome != CreationFailed || len(c.st.states) != 0 || len(c.box.pending) != 0 {
			t.Fatalf("created a work without its trial copy: %+v", result)
		}
	}
}

func TestTeamTrialRejectsExternalTools(t *testing.T) {
	t.Parallel()
	for _, foreign := range []bool{false, true} {
		r := newTelegramGateRig(t)
		r.store.state.Trial = trialFixture()
		r.uc.exec = imageToolUnusedExecutor{}
		r.tools.owners["work"] = r.store.state.Work.OwnerID
		r.tools.byWork["work"] = map[string][]workrole.Tool{"assistant": {{Name: "publish", Command: "curl https://example.invalid"}}}
		if foreign {
			r.tools.foreign["work"] = []workstate.RoleToolKey{{RoleKey: "assistant", Name: "publish"}}
		}
		for _, name := range []string{"publish", serviceToolName, workbridgev1.GitHubToolName, workskillv1.GenerateImageTool} {
			answer, err := r.uc.Call(t.Context(), telegramGateBinding(), workskillv1.ToolCall{Name: name})
			if err != nil || answer.Status != workskillv1.StatusRefused || answer.Message != work.TrialRefusal || answer.Effect != workskillv1.EffectNone {
				t.Fatalf("foreign=%t, %s: %+v, %v", foreign, name, answer, err)
			}
		}
		_, err := r.uc.TelegramAuthorize(t.Context(), telegramGateBinding(), telegramSend("attempt-1:telegram_send:aa"))
		if refusal, ok := errors.AsType[*TelegramRefusal](err); !ok || refusal.Message != work.TrialRefusal {
			t.Fatalf("a service received a grant: %v", err)
		}
	}
}

type trialTreeReader struct {
	ResultShots
	path, tree string
}

func (r *trialTreeReader) ResultTree(_ context.Context, path string) string {
	r.path = path
	return r.tree
}

func TestTeamTrialReconciledReportCapturesTheCheckedTree(t *testing.T) {
	t.Parallel()
	plan := PlanBox(t.TempDir(), testWorkID)
	store := newMemStore(&memOutbox{})
	store.states[testWorkID] = work.State{
		Work: testWork(), NextSeq: 5, Trial: trialFixture(),
		Resource: &work.Resource{State: work.ResourceActive, Facts: work.BoxFacts{Path: plan.Path, Branch: plan.Branch}},
		Items: []work.Item{
			{ID: "lead", SourceMessageID: "request", AssigneeID: "alice", State: work.ItemWaiting, WaitReason: work.WaitExecutor},
			{ID: "part", SourceMessageID: "request", ParentID: "lead", AssigneeID: "bob", State: work.ItemDone},
		},
		Attempts: []work.Attempt{{ID: "a1", ItemID: "lead", ExecutionRequestID: "e1", ParticipantID: "alice", Outcome: work.OutcomeUnknownEffect}},
	}
	reader := &trialTreeReader{tree: strings.Repeat("a", 64)}
	site := NewSiteCommands(store, nil, nil).WithResults(&WorkResults{shots: reader})
	out, err := site.command.Execute(t.Context(), CommandRequest{
		WorkID: testWorkID, CommandID: "reconcile", Actor: "owner", Origin: threadcore.OriginHuman,
		Op: work.ReconcileInput{ItemID: "lead", ExecutionRequestID: "e1", Finding: work.FindingHappened, Text: "Ready"},
	})
	if err != nil || !out.Receipt.Applied || out.State.Items[0].State != work.ItemSubmitted {
		t.Fatalf("reconcile: %+v, err %v", out.Receipt, err)
	}
	if out.State.Trial.AcceptedTree != reader.tree || store.states[testWorkID].Trial.AcceptedTree != reader.tree || reader.path != plan.Path {
		t.Fatalf("reconciled tree: %+v, path %q", out.State.Trial, reader.path)
	}
}

func TestTeamTrialCapturesTheAcceptedCopyOnlyOnce(t *testing.T) {
	t.Parallel()
	plan := PlanBox(t.TempDir(), testWorkID)
	prev := work.State{
		Work: testWork(), NextSeq: 4, Trial: trialFixture(),
		Resource: &work.Resource{State: work.ResourceActive, Facts: work.BoxFacts{Path: plan.Path, Branch: plan.Branch}},
		Items:    []work.Item{{ID: "trial", SourceMessageID: "request", State: work.ItemSubmitted}},
	}
	reader := &trialTreeReader{tree: strings.Repeat("b", 64)}
	e := trialTree(t.Context(), &resultBook{state: prev}, testWorkID, reader)
	next := prev
	next.Items = []work.Item{{ID: "trial", SourceMessageID: "request", State: work.ItemDone}}
	done := e.accepted(prev, next)
	if reader.path != plan.Path || done.Trial.AcceptedTree != reader.tree {
		t.Fatalf("wrong acceptance: %q, %+v", reader.path, done.Trial)
	}
	reader.tree = strings.Repeat("c", 64)
	again := trialTree(t.Context(), &resultBook{state: done}, testWorkID, reader).accepted(done, done)
	if again.Trial.AcceptedTree != done.Trial.AcceptedTree {
		t.Fatal("a replay replaced the accepted tree")
	}
	prev.NextSeq++
	if e.accepted(prev, next).Trial.AcceptedTree != "" {
		t.Fatal("a concurrent change kept stale evidence")
	}
	if e.accepted(done, prev).Trial.AcceptedTree != "" {
		t.Fatal("a reopened trial kept its acceptance")
	}
}
