package workruntime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type assistantInterruptionTestJournal struct {
	selectJournal
	workstate.RoleToolStore
	st         work.State
	transition workstate.Transition
}

func (j *assistantInterruptionTestJournal) Load(context.Context, string) (work.State, error) {
	return j.st, nil
}

func (*assistantInterruptionTestJournal) Folder(context.Context, string) (path, mode string, found bool, err error) {
	return "", "", false, nil
}

func (*assistantInterruptionTestJournal) ToolCalls(context.Context, string) ([]workstate.ToolCall, error) {
	return []workstate.ToolCall{
		{ExecutionRequestID: "prior", ToolName: "publish", Outcome: workstate.ToolSucceeded, External: true},
		{ExecutionRequestID: "another", ToolName: "other-action", Outcome: workstate.ToolSucceeded, External: true},
	}, nil
}

func (j *assistantInterruptionTestJournal) ReserveAssistantStart(ctx context.Context, req workleasev1.StartRequest, fn workstate.Transition) error {
	j.transition = fn
	return j.selectJournal.ReserveAssistantStart(ctx, req, fn)
}

func (j *assistantInterruptionTestJournal) ReadAssistantStart(context.Context, string) (req workleasev1.StartRequest, version int64, pending bool, err error) {
	return j.starts[0], 0, true, nil
}

func TestLocalAssistantInterruptedStartBindsPreviousActionNote(t *testing.T) {
	in, command := selectCommand(t, "Continue")
	lease := selectLease(t, 1)
	in.Scope = lease.Grant.Scope
	_, itemID, err := ownerMessageOf(command)
	if err != nil {
		t.Fatal(err)
	}
	rep := lease.Participants[0].ParticipantID
	journal := &assistantInterruptionTestJournal{st: work.State{
		Work:  work.Work{ID: lease.Grant.Scope.WorkID, RepresentativeID: rep, Limits: work.Limits{MaxAttempts: 3}},
		Items: []work.Item{{ID: itemID, AssigneeID: rep, State: work.ItemReady, Generation: 1}},
		Attempts: []work.Attempt{{
			ID: "previous", ExecutionRequestID: "prior", ItemID: itemID, ParticipantID: rep,
			Generation: 1, Outcome: work.OutcomeFailed, FailureReason: "external_done:github_push",
		}},
	}}
	dispatch := NewAssistantDispatch(journal, nil)
	selector := NewAssistantSelector(selectLeases{lease: lease}, journal, dispatch, func() (string, error) { return "new-turn", nil }, assistantTestClock{})
	if err := selector.RouteOwnerInput(t.Context(), in, command); err != nil {
		t.Fatal(err)
	}
	if len(journal.starts) != 1 {
		t.Fatalf("local starts = %d, want 1", len(journal.starts))
	}
	start := journal.starts[0]
	if err := start.ValidateForLocalVersion(workleasev1.LocalInputVersion); err != nil {
		t.Fatalf("the added context broke the journaled digest: %v", err)
	}
	if ctx := start.Payload.Context; start.Payload.Text != "Continue" ||
		!strings.Contains(ctx, "Already done outside the copy, do not repeat: publish.") ||
		!strings.Contains(ctx, "The owner confirmed that the external action is done: github_push.") ||
		strings.Contains(ctx, "other-action") {
		t.Fatalf("wrong previous attempt in local input: %+v", start.Payload)
	}
	changed := journal.st
	changed.Attempts = nil
	if _, _, _, err := journal.transition(changed); !errors.Is(err, workstate.ErrNotAccepted) {
		t.Fatalf("a stale note passed the journal transaction: %v", err)
	}
	journal.st.Attempts = append(journal.st.Attempts, work.Attempt{ExecutionRequestID: start.ExecutionRequestID})
	if err := selector.RouteOwnerInput(t.Context(), in, command); err != nil {
		t.Fatal(err)
	}
	if len(journal.starts) != 2 || journal.starts[1].RequestDigest != start.RequestDigest {
		t.Fatal("reserving the same Start again changed its journaled request")
	}
}
