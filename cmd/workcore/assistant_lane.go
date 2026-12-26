package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worklocalbroker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

const (
	// assistantWaitMS is the wait of one attempt, the most the lane contract allows (workleasev1.WaitChangesRequest).
	assistantWaitMS = 20_000
	// assistantLaneBatch bounds how many attempts one pass reads from each list.
	assistantLaneBatch = 16
	// assistantLanePause is the pause before the next pass after a pass that failed or made no progress.
	assistantLanePause = time.Second
)

// assistantLaneStore lists the executions of the local lane that the dispatcher drives (IMPL-083 phase 4).
type assistantLaneStore interface {
	PendingAssistantStarts(ctx context.Context, limit int) ([]string, error)
	ActiveAssistantStarts(ctx context.Context, limit int) ([]string, error)
}

// assistantLaneDispatch is the part of the dispatcher that the lane drives.
type assistantLaneDispatch interface {
	Deliver(ctx context.Context, executionID string) error
	Wait(ctx context.Context, executionID string, waitMS int64) error
}

// assistantLaneClient is the part of the local lane client that the broker port needs; *worklocalbroker.Client has it.
type assistantLaneClient interface {
	Start(ctx context.Context, req workleasev1.StartRequest) (worklocalbroker.State, error)
	Status(ctx context.Context, req workleasev1.StatusRequest) (worklocalbroker.State, error)
	WaitChanges(ctx context.Context, req workleasev1.WaitChangesRequest) (worklocalbroker.State, error)
}

// assistantHostClient is the whole local lane client of the work core: the broker port and the visible relay. *worklocalbroker.Client
// has both.
type assistantHostClient interface {
	assistantLaneClient
	assistantRelayClient
	workruntime.AssistantLeases
}

// assistantBroker adapts the lane client to the broker port of the dispatcher. The state passes unchanged: the lane
// state and the provider turn the transport attests.
type assistantBroker struct {
	client assistantLaneClient
}

var _ workruntime.AssistantBroker = assistantBroker{}

// Start offers one journaled Start to the Host and returns the state of its attempt.
func (b assistantBroker) Start(ctx context.Context, req workleasev1.StartRequest) (workruntime.AssistantBrokerState, error) {
	st, err := b.client.Start(ctx, req)
	if err != nil {
		return workruntime.AssistantBrokerState{}, err
	}
	return brokerState(st), nil
}

// Status returns the last durable state of an exact attempt.
func (b assistantBroker) Status(ctx context.Context, req workleasev1.StatusRequest) (workruntime.AssistantBrokerState, error) {
	st, err := b.client.Status(ctx, req)
	if err != nil {
		return workruntime.AssistantBrokerState{}, err
	}
	return brokerState(st), nil
}

// WaitChanges waits for the attempt to move past the observed version, or for the bounded wait to pass.
func (b assistantBroker) WaitChanges(ctx context.Context, req workleasev1.WaitChangesRequest) (workruntime.AssistantBrokerState, error) {
	st, err := b.client.WaitChanges(ctx, req)
	if err != nil {
		return workruntime.AssistantBrokerState{}, err
	}
	return brokerState(st), nil
}

// brokerState converts a lane state to the broker state of the dispatcher without loss.
func brokerState(st worklocalbroker.State) workruntime.AssistantBrokerState {
	return workruntime.AssistantBrokerState{State: st.State, NativeTurnID: st.NativeTurnID}
}

// assistantLane is the local assistant lane of this work core: the ordered intake of its commands and the dispatcher
// that offers the representative's Starts to the Host and watches their attempts (IMPL-083 phase 4).
type assistantLane struct {
	store    assistantLaneStore
	dispatch assistantLaneDispatch
	intake   *workruntime.AssistantIntake
	// skipped holds the executions the Host refused as conflicting or invalid; they are not asked again until a restart.
	skipped map[string]bool
	// relay answers the visible preview of this work core through the same client as the broker port.
	relay assistantRelayClient
	// route takes an accepted owner message to the local start of the representative and retries the claims it could not take
	// (IMPL-083 phase 4 L4W).
	route *workruntime.AssistantSelector
}

// newAssistantLane wires the intake and the dispatcher to the store and the lane client.
func newAssistantLane(store *worksqlite.Store, client assistantHostClient, runs workruntime.ProjectRuns, clk ports.Clock) *assistantLane {
	dispatch := workruntime.NewAssistantDispatch(store, assistantBroker{client: client}).WithTeam(store).WithStack(newProjectKit().InspectStack).WithRuns(runs)
	return &assistantLane{
		store:    store,
		dispatch: dispatch,
		intake:   workruntime.NewAssistantIntake(store, clk).WithLocalClaims(),
		skipped:  map[string]bool{},
		relay:    client,
		route:    workruntime.NewAssistantSelector(client, store, dispatch, idgen.NewRandom().NewID, clk),
	}
}

// assistantPass is what one pass of the lane did: whether a call succeeded, and whether a call failed.
type assistantPass struct {
	progressed bool
	failed     bool
}

// pass delivers each Start that is not accepted yet once and waits once for each started attempt. An error is returned
// only when the local store fails; a failed call is logged and the pass goes on with the next attempt.
func (l *assistantLane) pass(ctx context.Context, logger *slog.Logger) (assistantPass, error) {
	var out assistantPass
	if l.route != nil {
		// The claims whose route failed are asked again before the Starts are delivered, so a Start they reserve goes out in this pass.
		if routed, err := l.route.RetryClaims(ctx, assistantLaneBatch); err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "assistant lane: a claimed owner message is not routed yet; it is asked again later or given back to the schedule",
				slog.String("error", err.Error()))
		} else if routed > 0 {
			out.progressed = true
		}
	}
	pending, err := l.store.PendingAssistantStarts(ctx, assistantLaneBatch)
	if err != nil {
		return out, fmt.Errorf("list pending assistant starts: %w", err)
	}
	for _, id := range pending {
		if ctx.Err() != nil {
			return out, nil
		}
		if l.skipped[id] {
			continue
		}
		l.settle(ctx, logger, &out, id, "deliver", l.dispatch.Deliver(ctx, id))
	}
	active, err := l.store.ActiveAssistantStarts(ctx, assistantLaneBatch)
	if err != nil {
		return out, fmt.Errorf("list active assistant starts: %w", err)
	}
	for _, id := range active {
		if ctx.Err() != nil {
			return out, nil
		}
		if l.skipped[id] {
			continue
		}
		l.settle(ctx, logger, &out, id, "wait", l.dispatch.Wait(ctx, id, assistantWaitMS))
	}
	return out, nil
}

// settle records the outcome of one call. A failure that the Host answers as unavailable keeps its execution in its list,
// so the next pass asks again with the same key; a conflict or an invalid answer skips the execution; any other failure is
// asked again at the next pass. The log never carries the text of an input.
func (l *assistantLane) settle(ctx context.Context, logger *slog.Logger, out *assistantPass, id, call string, err error) {
	if err == nil {
		out.progressed = true
		return
	}
	if ctx.Err() != nil {
		return
	}
	out.failed = true
	switch {
	case errors.Is(err, worklocalbroker.ErrUnavailable):
		logger.WarnContext(ctx, "assistant lane: the host is unavailable; the same call is asked again",
			slog.String("call", call), slog.String("execution", id), slog.String("error", err.Error()))
	case errors.Is(err, worklocalbroker.ErrConflict), errors.Is(err, worklocalbroker.ErrInvalid), errors.Is(err, workleasev1.ErrInvalid):
		l.skipped[id] = true
		logger.ErrorContext(ctx, "assistant lane: the attempt is refused and is not asked again until the work core restarts",
			slog.String("call", call), slog.String("execution", id), slog.String("error", err.Error()))
	default:
		logger.WarnContext(ctx, "assistant lane: the call failed; it is asked again at the next pass",
			slog.String("call", call), slog.String("execution", id), slog.String("error", err.Error()))
	}
}

// runAssistantLane runs the passes of the lane until ctx ends. A pass that failed or made no progress is followed by a
// pause, so an unavailable host is not asked in a loop. A failure of the local store stops the lane.
func runAssistantLane(ctx context.Context, lane *assistantLane, logger *slog.Logger) error {
	for ctx.Err() == nil {
		out, err := lane.pass(ctx, logger)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if out.progressed && !out.failed {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(assistantLanePause):
		}
	}
	return nil
}

// assistantLanes holds the lane of each store of this process, as boxResources does, so that the commands of the site and
// the lane loop reach one intake (IMPL-083 phase 4). Only openAssistantLane stores into it.
var assistantLanes sync.Map //nolint:gochecknoglobals // one lane per store of this process, set once at start

// assistantLaneOf returns the lane of the store, or nil when the store has none.
func assistantLaneOf(store *worksqlite.Store) *assistantLane {
	v, ok := assistantLanes.Load(store)
	if !ok {
		return nil
	}
	return v.(*assistantLane) //nolint:forcetypeassert // only openAssistantLane stores into the map
}

// assistantActsOf returns the representative action use case of the store when its lane is on (IMPL-083 phase 4 L6), and nil otherwise, so
// the host callback is refused without the lane. The preview renders and receipts the visible messages through the host's relay to
// Messenger; a neighbour that does not answer refuses a visible action with preview_unavailable.
func assistantActsOf(store *worksqlite.Store, github workruntime.GitHubReader) workapi.AssistantActs {
	lane := assistantLaneOf(store)
	if lane == nil {
		return nil
	}
	act, err := workruntime.NewAssistantAct(store, store, relayPreview{client: lane.relay}, clock.NewSystem())
	if err != nil {
		panic(fmt.Errorf("build the assistant action: %w", err))
	}
	return act.WithNativeTurnRefresh(lane.dispatch.Deliver).WithGitHub(github)
}

// openAssistantLane configures the lane of the store from WORKCORE_ASSISTANT_*. Without them the lane is off and nothing
// changes. With them it reads the secret from the inherited descriptor and registers the lane; the secret is not kept.
// runs is what the computer ran for the works, nil when it is not known.
func openAssistantLane(store *worksqlite.Store, timeout time.Duration, runs workruntime.ProjectRuns) error {
	lane, err := config.LoadWorkCoreAssistant()
	if err != nil {
		return err
	}
	if !lane.Enabled() {
		return nil
	}
	secret, err := readAssistantSecret(lane.SecretFD)
	if err != nil {
		return err
	}
	client := worklocalbroker.NewClient(lane.Socket, secret, timeout)
	clear(secret)
	assistantLanes.Store(store, newAssistantLane(store, client, runs, clock.NewSystem()))
	return nil
}

// scopeRefresh asks Core for the next Bridge grant of the Work of scope and records it when it names a later route epoch, which moves the
// Work to the scope Core rotated it to once its local attempts are closed (IMPL-083 phase 4).
func scopeRefresh(store *worksqlite.Store, grants workruntime.BridgeGrants) workruntime.ScopeRefresh {
	return func(ctx context.Context, scope workleasev1.WorkScope) (bool, error) {
		st, err := store.Load(ctx, scope.WorkID)
		if err != nil {
			return false, err
		}
		grant, found, err := grants.BridgeGrant(ctx, st.Work)
		if err != nil || !found || grant.Scope.WorkID != scope.WorkID || grant.Scope.RouteEpoch <= scope.RouteEpoch {
			return false, err
		}
		if err := store.SaveBridgeGrant(ctx, grant); err != nil {
			return false, err
		}
		return true, nil
	}
}

// readAssistantSecret reads the 32-byte secret from the inherited descriptor fd and closes the descriptor, whatever the
// outcome. The error names the descriptor and never the secret.
func readAssistantSecret(fd int) ([]byte, error) {
	f := os.NewFile(uintptr(fd), "workcore-assistant-secret")
	if f == nil {
		return nil, fmt.Errorf("WORKCORE_ASSISTANT_SECRET_FD %d is not an open descriptor", fd)
	}
	defer func() { _ = f.Close() }()
	secret, err := worklocalbroker.ReadSecret(f)
	if err != nil {
		return nil, fmt.Errorf("read the assistant secret: %w", err)
	}
	return secret, nil
}
