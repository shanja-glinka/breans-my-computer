package workruntime

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestScheduleWritesAttemptAndExecuteInOneApply checks that Schedule commits the attempt, the new state
// and the execute request in one store write, and that it calls no executor inside the transaction.
func TestScheduleWritesAttemptAndExecuteInOneApply(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")

	applies := r.st.applies
	res := r.schedule(t)
	if !res.Receipt.Applied {
		t.Fatal("schedule did not apply")
	}
	if got := r.st.applies - applies; got != 1 {
		t.Fatalf("schedule made %d store writes, want one", got)
	}
	if len(r.exec.started) != 0 {
		t.Fatalf("schedule called the executor inside the transaction: %v", r.exec.started)
	}
	st := r.st.states[testWorkID]
	if len(st.Attempts) != 1 || st.Attempts[0].Outcome != work.OutcomeOpen {
		t.Fatalf("attempts after schedule: %+v, want one open attempt", st.Attempts)
	}
	pending := r.pending(t)
	if len(pending) != 1 || pending[0].Outgoing.Kind != work.OutgoingExecute {
		t.Fatalf("outbox after schedule: %+v, want one execute request", pending)
	}
	if pending[0].Outgoing.ExecutionRequestID != st.Attempts[0].ExecutionRequestID {
		t.Fatal("the execute request does not name the attempt it was written with")
	}
	if st.Attempts[0].ID == st.Attempts[0].ExecutionRequestID {
		t.Fatal("the execution request id is the attempt id; it must be its own id")
	}
}

type scheduledTeam struct{ docFolders }

func (scheduledTeam) ReplaceParticipantNames(context.Context, string, map[string]string) error {
	return nil
}

func (scheduledTeam) ParticipantNames(context.Context, string) (map[string]string, error) {
	return nil, nil
}

func TestScheduleReadsTheFolderStackForTheTurn(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	writeDoc(t, folder, "AGENTS.md", "Repository-specific instructions.")
	for _, readable := range []bool{false, true} {
		r := newRig()
		w := testWork()
		w.Participants[0].Roles = []string{"developer"}
		w.Participants[0].DefaultRole = "developer"
		if _, err := r.reg.Execute(t.Context(), RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: w}); err != nil {
			t.Fatal(err)
		}
		r.confirmRegistrations(t)
		r.accept(t, "accept-1", "msg-1")
		docs := docFolders{path: folder, mode: workbridgev1.WorkspaceRead, found: true}
		calls := 0
		r.sched.WithTeam(scheduledTeam{docs}).WithRepoDocs(NewRepoDocs(docs)).WithStack(func(path string) *workbridgev1.FolderStack {
			if path != folder {
				t.Fatalf("read %q, want the bound folder %q", path, folder)
			}
			calls++
			if !readable {
				return nil
			}
			return &workbridgev1.FolderStack{Names: []string{"python"}}
		})
		result := r.schedule(t)
		if calls != 1 || len(result.State.Attempts) != 1 {
			t.Fatalf("folder reads: %d; attempts: %+v", calls, result.State.Attempts)
		}
		snapshotText := result.State.Attempts[0].Snapshot.Context
		if !strings.Contains(snapshotText, "Repository-specific instructions.") ||
			strings.Contains(snapshotText, "Project stack: python.") != readable || strings.Contains(snapshotText, folder) {
			t.Fatalf("turn context: %q", snapshotText)
		}
	}
}

// TestScheduleGivesNoSlotToAWorkWithoutRoute pins IMPL-084 phase 2-2g: a work Core holds no route of gets no run slot, so the schedule
// writes no attempt and no execute request for it, and logs the reason. The same work gets its slot once it is routed.
func TestScheduleGivesNoSlotToAWorkWithoutRoute(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.st.unrouted = map[string]bool{testWorkID: true}

	var logs bytes.Buffer
	r.sched.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))

	r.schedule(t)
	if n := len(r.st.states[testWorkID].Attempts); n != 0 {
		t.Fatalf("a work without a route got %d attempts, want none", n)
	}
	if pending := r.pending(t); len(pending) != 0 {
		t.Fatalf("a work without a route queued %+v, want no execute request", pending)
	}
	if !strings.Contains(logs.String(), "work has no route") || !strings.Contains(logs.String(), "work_id="+testWorkID) {
		t.Fatalf("the schedule did not log why the work got no slot: %q", logs.String())
	}

	r.st.unrouted = nil
	r.schedule(t)
	if n := len(r.st.states[testWorkID].Attempts); n != 1 {
		t.Fatalf("a routed work got %d attempts after its route opened, want one", n)
	}
}

// TestScheduleWithNilLoggerLogsNothing checks that a nil log is a discard logger: a work without a route still gets no slot, and
// the schedule does not fail to log the reason.
func TestScheduleWithNilLoggerLogsNothing(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.st.unrouted = map[string]bool{testWorkID: true}
	r.sched.WithLogger(nil)

	r.schedule(t)
	if n := len(r.st.states[testWorkID].Attempts); n != 0 {
		t.Fatalf("a work without a route got %d attempts with a nil log, want none", n)
	}
}

// fakeCoreGrants is Core's side of the Bridge grant call for a test: it answers the grant it holds, or none while the Work is not linked.
type fakeCoreGrants struct {
	grant workleasev1.RouteGrant
	found bool
	err   error
	asks  int
}

// BridgeGrant counts the ask and answers what the test set.
func (f *fakeCoreGrants) BridgeGrant(context.Context, work.Work) (workleasev1.RouteGrant, bool, error) {
	f.asks++
	return f.grant, f.found, f.err
}

// coreGrant is a Bridge grant of testWorkID on route epoch 1 for counters 1 to 4.
func coreGrant() workleasev1.RouteGrant {
	scope := workleasev1.WorkScope{OwnerID: "owner", WorkID: testWorkID, ContainerID: "container", ConversationID: "conv", BindingEpoch: 1, RouteEpoch: 1}
	return workleasev1.RouteGrant{Scope: scope, Route: workleasev1.RouteBridge, FirstCounter: 1, LastCounter: 4, Proof: "proof"}
}

// TestScheduleTakesTheFirstRouteFromCore pins IMPL-084 phase 2-2g-c: a Work Workcore holds no route of asks Core for its Bridge grant,
// stores it as its route and gets its slot on a key of that grant in the same schedule.
func TestScheduleTakesTheFirstRouteFromCore(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.st.unrouted = map[string]bool{testWorkID: true}
	core := &fakeCoreGrants{grant: coreGrant(), found: true}
	r.sched.WithBridgeGrants(core)

	r.schedule(t)
	if core.asks != 1 {
		t.Fatalf("Core was asked %d times for the first grant, want once", core.asks)
	}
	if got := r.st.bridge[testWorkID]; len(got) != 1 || got[0].Scope.RouteEpoch != 1 {
		t.Fatalf("stored grants %+v, want the one grant of Core", got)
	}
	attempts := r.st.states[testWorkID].Attempts
	if len(attempts) != 1 {
		t.Fatalf("the Work got %d attempts, want one", len(attempts))
	}
	if g, ok, err := r.st.BridgeGrantOf(context.Background(), testWorkID, attempts[0].ExecutionRequestID); err != nil || !ok || g.Proof != "proof" {
		t.Fatalf("the run key %q is not a key of the grant of Core: %+v %v %v", attempts[0].ExecutionRequestID, g, ok, err)
	}
}

// TestScheduleWaitsForCoreToOpenTheRoute checks that Core's answer of no grant gives no slot, logs the reason once for the Work, asks
// again only after the backoff, and gives the slot on the tick after Core opens the route.
func TestScheduleWaitsForCoreToOpenTheRoute(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.st.unrouted = map[string]bool{testWorkID: true}
	core := &fakeCoreGrants{}
	clk := &stepClock{now: time.Unix(1000, 0)}
	var logs bytes.Buffer
	r.sched.WithBridgeGrants(core).WithClock(clk).WithFirstGrantBackoff(time.Second).WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))

	r.schedule(t)
	r.schedule(t) // inside the backoff: Core is not asked
	if core.asks != 1 || len(r.st.states[testWorkID].Attempts) != 0 {
		t.Fatalf("asks %d attempts %d, want one ask and no attempt inside the backoff", core.asks, len(r.st.states[testWorkID].Attempts))
	}
	clk.now = clk.now.Add(time.Second)
	r.schedule(t)
	if core.asks != 2 {
		t.Fatalf("Core was asked %d times after the backoff, want twice", core.asks)
	}
	if n := strings.Count(logs.String(), "work has no route"); n != 1 {
		t.Fatalf("the reason was logged %d times, want once: %q", n, logs.String())
	}

	core.grant, core.found = coreGrant(), true
	// The second unanswered ask waits twice the interval (IMPL-084 C1): the route is taken once that backoff has passed.
	clk.now = clk.now.Add(2 * time.Second)
	r.schedule(t)
	if n := len(r.st.states[testWorkID].Attempts); n != 1 {
		t.Fatalf("the Work got %d attempts once Core opened its route, want one", n)
	}
}

// TestScheduleLeavesALocallyRoutedWorkToItsRoute checks that a Work which already has a route does not ask Core for a first grant.
func TestScheduleLeavesALocallyRoutedWorkToItsRoute(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	core := &fakeCoreGrants{grant: coreGrant(), found: true}
	r.sched.WithBridgeGrants(core)

	r.schedule(t)
	if core.asks != 0 || len(r.st.bridge) != 0 {
		t.Fatalf("Core was asked %d times and %+v stored for a Work that already has a route, want neither", core.asks, r.st.bridge)
	}
	if n := len(r.st.states[testWorkID].Attempts); n != 1 {
		t.Fatalf("the routed Work got %d attempts, want one", n)
	}
}

// TestScheduleRefusesAnInvalidFirstGrant checks that a grant of another Work or lane is neither stored nor given a slot.
func TestScheduleRefusesAnInvalidFirstGrant(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.st.unrouted = map[string]bool{testWorkID: true}
	bad := coreGrant()
	bad.Scope.WorkID = "other-work"
	r.sched.WithBridgeGrants(&fakeCoreGrants{grant: bad, found: true})

	_, err := r.sched.Execute(context.Background(), ScheduleRequest{WorkID: testWorkID})
	if !errors.Is(err, workleasev1.ErrInvalid) {
		t.Fatalf("a grant of another Work gave %v, want ErrInvalid", err)
	}
	if len(r.st.bridge) != 0 || len(r.st.states[testWorkID].Attempts) != 0 {
		t.Fatalf("a refused grant was stored or got a slot: %+v", r.st.bridge)
	}
}
