package main

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// fakeCoreRoutes is the Core side of the Bridge grant call for the fixtures of this package (IMPL-084 phase 2-2g-c): a work is routed only
// by a grant Core signed, so a fixture work takes its first route the way production does. Like a confirmed registration it first
// stores the container id Core named for the work, and it answers a grant of route epoch 1 whose counters cover every key a fixture asks.
type fakeCoreRoutes struct {
	store *worksqlite.Store
}

// BridgeGrant stores the container of the work as the answer to its registration does, and returns the Bridge grant of its first route.
func (c fakeCoreRoutes) BridgeGrant(ctx context.Context, w work.Work) (workleasev1.RouteGrant, bool, error) {
	if err := c.store.SetContainerID(ctx, w.ID, "container-"+w.ID); err != nil {
		return workleasev1.RouteGrant{}, false, err
	}
	scope := workleasev1.WorkScope{
		OwnerID: w.OwnerID, WorkID: w.ID, ContainerID: "container-" + w.ID, ConversationID: "conversation-" + w.ID, BindingEpoch: 1, RouteEpoch: 1,
	}
	return workleasev1.RouteGrant{Scope: scope, Route: workleasev1.RouteBridge, FirstCounter: 1, LastCounter: 1 << 20, Proof: "fake-core-proof"}, true, nil
}

// testSchedule is the schedule of a fixture whose works get their first route from fakeCoreRoutes.
func testSchedule(store *worksqlite.Store) *workruntime.Schedule {
	return workruntime.NewSchedule(store, idgen.NewRandom()).WithBridgeGrants(fakeCoreRoutes{store: store})
}

// coreRoutedExecutor is an executor that also answers Bridge grants, as the bridge to Core does.
type coreRoutedExecutor struct {
	workstate.Executor
	workruntime.BridgeGrants
}

// withCoreRoutes lets the scheduler of a fixture take the first route of each work from fakeCoreRoutes, through the executor it runs.
func withCoreRoutes(store *worksqlite.Store, exec workstate.Executor) workstate.Executor {
	return coreRoutedExecutor{Executor: exec, BridgeGrants: fakeCoreRoutes{store: store}}
}
