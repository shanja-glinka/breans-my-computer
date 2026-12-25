package worksqlite_test

import (
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
)

// A silent end closes the semantic step of its attempt, so the host ends the attempt Completed with that action and the digest of its
// request; a NoFinalAction contradicts the journal and is refused (IMPL-083 phase 4).
func TestSilentFinalSettlesACompletedTerminal(t *testing.T) {
	f := openAssistantFixture(t)
	input := f.accept(t, 1)
	req := f.reserve(t, input)
	running := f.observeRunning(t, req)
	action := assistantAction(t, req, "final", "silent", input.Origin)
	ack, err := f.store.CommitAssistantFinal(t.Context(), action, nil, noChange)
	if err != nil || !ack.Matches(action) || ack.Outcome != "applied" {
		t.Fatalf("silent final: %+v %v", ack, err)
	}
	terminal := func(end workleasev1.EndState) workleasev1.LocalState {
		state := running
		state.Version++
		state.Stage = workleasev1.Terminal
		state.Terminal = &workleasev1.LocalTerminalV1{
			Header: wire.V1(), ExecutionRequestID: req.ExecutionRequestID, NativeTurnID: "native-turn", ReportRevision: 1,
			EndState: end, ObservedUsage: &workleasev1.Usage{},
		}
		if end == workleasev1.Completed {
			state.Terminal.FinalActionKey, state.Terminal.FinalDigest = &action.InputSet.ActionKey, ack.RequestDigest
		}
		return state
	}
	if err := f.store.ObserveAssistantState(t.Context(), req.Attempt, terminal(workleasev1.NoFinalAction), ""); !errors.Is(err, worksqlite.ErrAssistantConflict) {
		t.Fatalf("NoFinalAction after a silent final: %v", err)
	}
	if err := f.store.ObserveAssistantState(t.Context(), req.Attempt, terminal(workleasev1.Completed), ""); err != nil {
		t.Fatalf("Completed with the silent final: %v", err)
	}
}
