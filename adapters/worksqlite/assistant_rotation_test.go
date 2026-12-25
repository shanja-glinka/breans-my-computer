package worksqlite_test

import (
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// A grant of a later route epoch of the Work moves it to the scope Core rotated it to, once no local attempt of the earlier epoch is open.
// An input Core queued under the earlier epoch still comes in its place afterwards, and an input of an epoch past the Work's is refused
// until its grant moves the Work (IMPL-083 phase 4 rotation).
func TestALaterRouteEpochMovesTheWorkOnceItsLocalAttemptsAreClosed(t *testing.T) {
	f := openAssistantFixture(t)
	input := f.accept(t, 1)
	req := f.reserve(t, input)
	running := f.observeRunning(t, req)
	next := f.grant
	next.Scope.RouteEpoch++
	if err := f.store.SaveAssistantGrant(t.Context(), next); !errors.Is(err, worksqlite.ErrAssistantScope) {
		t.Fatalf("a later epoch while a local attempt is open: %v", err)
	}
	running.Version++
	running.Stage = workleasev1.Terminal
	running.Terminal = &workleasev1.LocalTerminalV1{
		Header: wire.V1(), ExecutionRequestID: req.ExecutionRequestID, NativeTurnID: "native-turn", ReportRevision: 1,
		EndState: workleasev1.NoFinalAction, ObservedUsage: &workleasev1.Usage{},
	}
	if err := f.store.ObserveAssistantState(t.Context(), req.Attempt, running, ""); err != nil {
		t.Fatal(err)
	}
	later := next
	later.Scope.RouteEpoch++
	early, command := assistantMessage(later, 2)
	if _, _, err := workruntime.NewAssistantIntake(f.store, testClock()).Apply(t.Context(), early, command); !errors.Is(err, workstate.ErrAssistantScope) {
		t.Fatalf("an input of an epoch past the Work's: %v", err)
	}
	if err := f.store.SaveAssistantGrant(t.Context(), next); err != nil {
		t.Fatalf("a later epoch once the attempts are closed: %v", err)
	}
	if epoch, routed, err := f.store.WorkRouteEpoch(t.Context(), workID); err != nil || !routed || epoch != next.Scope.RouteEpoch {
		t.Fatalf("epoch %d, routed %v, %v", epoch, routed, err)
	}
	f.accept(t, 2)
	if err := f.store.SaveAssistantGrant(t.Context(), f.grant); !errors.Is(err, worksqlite.ErrAssistantScope) {
		t.Fatalf("an earlier epoch moved the Work back: %v", err)
	}
}
