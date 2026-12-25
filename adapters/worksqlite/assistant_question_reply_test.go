package worksqlite_test

import (
	"encoding/json"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The owner's answer to a question the representative asked on the local lane is a linked reply: it continues the item that asked, the
// intake claims that item for the local lane, the schedule passes over it, and the next local Start takes it with the reply as its input
// (IMPL-083 phase 4 Q).
func TestLinkedReplyContinuesTheAskingItemOnTheLocalLane(t *testing.T) {
	f := openAssistantFixture(t)
	input, _ := f.acceptClaimed(t, 1)
	req := f.reserve(t, input)
	running := f.observeRunning(t, req)
	ask := assistantAction(t, req, "ask", "ask", input.Origin)
	c := questionCandidate(t, ask, "question-1")
	ask.Preview = &c.Preview
	asked := func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return st.Ask(work.AskInput{CommandRef: "ask-1", Origin: threadcore.OriginAgent, ExecutionRequestID: req.ExecutionRequestID, QuestionID: "question-1", Text: "Which one?"})
	}
	if ack, err := f.store.CommitAssistantFinal(t.Context(), ask, &c, asked); err != nil || ack.Outcome != "applied" {
		t.Fatalf("ask: %+v %v", ack, err)
	}
	st, err := f.store.Load(t.Context(), workID)
	if err != nil || itemState(t, st, input.ItemID) != work.ItemWaiting {
		t.Fatalf("the asking item does not wait: %v", err)
	}

	reply, command := assistantMessage(f.grant, 2)
	command.Args = json.RawMessage(`{"text":"The second one","replyToQuestionId":"question-1"}`)
	reply.Origin.SourceKind, reply.ItemID, reply.QuestionID = workleasev1.LinkedReply, input.ItemID, "question-1"
	rebindAssistantCommand(t, &reply, command)
	ack, answer, err := workruntime.NewAssistantIntake(f.store, testClock()).WithLocalClaims().Apply(t.Context(), reply, command)
	if err != nil || !ack.Matches(reply) || answer.Outcome != workstate.AckAccepted {
		t.Fatalf("linked reply: %+v %+v %v", ack, answer, err)
	}
	core := &coreGrants{grant: bridgeGrant(1, 8), found: true}
	st = scheduleOnce(t, f, core)
	if itemState(t, st, input.ItemID) != work.ItemReady || len(st.Attempts) != 1 {
		t.Fatalf("the answered item was not held for the local lane: %+v", st.Attempts)
	}
	// A second Start of the item waits until the process of the asking attempt has closed.
	running.Version++
	running.Stage = workleasev1.Terminal
	running.Terminal = &workleasev1.LocalTerminalV1{
		Header: wire.V1(), ExecutionRequestID: req.ExecutionRequestID, NativeTurnID: "native-turn", ReportRevision: 1,
		EndState: workleasev1.Completed, FinalActionKey: &ask.InputSet.ActionKey, FinalDigest: c.RenderDigest, ObservedUsage: &workleasev1.Usage{},
	}
	if err := f.store.ObserveAssistantState(t.Context(), req.Attempt, running, ""); err != nil {
		t.Fatal(err)
	}
	next := f.reserve(t, reply)
	st, err = f.store.Load(t.Context(), workID)
	if err != nil || len(st.Attempts) != 2 || st.Attempts[1].ExecutionRequestID != next.ExecutionRequestID ||
		st.Attempts[1].ItemID != input.ItemID || itemState(t, st, input.ItemID) != work.ItemRunning {
		t.Fatalf("the reply did not start the asking item again: %+v %v", st.Attempts, err)
	}
}

// questionCandidate is the staged question of an ask, as Messenger renders it.
func questionCandidate(t *testing.T, req workconvv1.ActRequest, questionID string) workconvv1.Candidate {
	t.Helper()
	c := assistantCandidate(t, req)
	c.Payload.Kind, c.Payload.QuestionID, c.Payload.Affect = workconvv1.WorkQuestion, questionID, nil
	c.Payload.TextID, c.Payload.Thread, c.Payload.Conversation = "question-text", "Which one?", "Which one?"
	digest, err := c.Payload.RenderDigest()
	if err != nil {
		t.Fatal(err)
	}
	c.RenderDigest, c.Preview.RenderDigest = digest, digest
	if c.Preview.Digest, err = c.Preview.PolicyDigest(); err != nil {
		t.Fatal(err)
	}
	return c
}
