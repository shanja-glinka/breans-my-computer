package workbridge

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// routeGrant is a Bridge grant of work-1 with counters 1..4 (IMPL-083 phase 4 L1).
func routeGrant() workleasev1.RouteGrant {
	return workleasev1.RouteGrant{
		Scope: workleasev1.WorkScope{OwnerID: "owner", WorkID: "work-1", ContainerID: "container", ConversationID: "conversation", BindingEpoch: 1, RouteEpoch: 1},
		Route: workleasev1.RouteBridge, FirstCounter: 1, LastCounter: 4, Proof: "test-signed-grant",
	}
}

// routedStates is a store that holds the Bridge grant of work-1, when held is set.
type routedStates struct {
	fixedStates
	held bool
}

func (r routedStates) WorkRouteEpoch(context.Context, string) (epoch int64, routed bool, err error) {
	return 1, true, nil
}

func (r routedStates) BridgeKeys(context.Context, string, int64, int) ([]string, error) {
	return nil, nil
}
func (r routedStates) SaveBridgeGrant(context.Context, workleasev1.RouteGrant) error { return nil }
func (r routedStates) BridgeGrantOf(_ context.Context, workID, id string) (workleasev1.RouteGrant, bool, error) {
	g := routeGrant()
	if !r.held || workID != g.Scope.WorkID || !g.Contains(id) {
		return workleasev1.RouteGrant{}, false, nil
	}
	return g, true, nil
}

var _ workstate.BridgeRoutes = routedStates{}

func TestBridgeGrantNegotiatesTheRouteVersion(t *testing.T) {
	grant := routeGrant()
	answer := workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: "7", RouteVersion: workleasev1.RouteGrantVersion, RouteGrant: &grant}
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) { machinehttp.WriteJSON(w, http.StatusOK, answer) })
	b := newBridge(t, srv, fixedStates{st: testState("7")})
	got, found, err := b.BridgeGrant(context.Background(), testState("7").Work)
	if err != nil || !found || got.FirstCounter != 1 || got.LastCounter != 4 || got.Route != workleasev1.RouteBridge {
		t.Fatalf("grant = %+v %v %v", got, found, err)
	}
	if fc.calls[0].path != "/internal/v1/hosts/host-1/work:register" || fc.calls[0].body["routeVersion"] != float64(workleasev1.RouteGrantVersion) {
		t.Fatalf("register call %s %v", fc.calls[0].path, fc.calls[0].body)
	}
	// A plain registration never asks for a grant.
	if err := b.Register(context.Background(), testState("7").Work); err != nil {
		t.Fatal(err)
	}
	if _, asked := fc.calls[1].body["routeVersion"]; asked {
		t.Fatalf("plain register asks for a grant: %v", fc.calls[1].body)
	}
}

func TestBridgeGrantDeclinedOrForeign(t *testing.T) {
	foreign := routeGrant()
	foreign.Scope.WorkID = "work-2"
	local := routeGrant()
	local.Route = workleasev1.RouteLocal
	for name, tc := range map[string]struct {
		answer    workbridgev1.RegisterResponse
		wantFound bool
		wantErr   bool
	}{
		"declined": {answer: workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: "7"}},
		"foreign":  {answer: workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: "7", RouteVersion: workleasev1.RouteGrantVersion, RouteGrant: &foreign}, wantErr: true},
		"local":    {answer: workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: "7", RouteVersion: workleasev1.RouteGrantVersion, RouteGrant: &local}, wantErr: true},
		"version":  {answer: workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: "7", RouteVersion: 9}, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) { machinehttp.WriteJSON(w, http.StatusOK, tc.answer) })
			b := newBridge(t, srv, fixedStates{st: testState("7")})
			_, found, err := b.BridgeGrant(context.Background(), testState("7").Work)
			if found != tc.wantFound || (err != nil) != tc.wantErr {
				t.Fatalf("found %v err %v", found, err)
			}
		})
	}
}

func TestStartOfRoutedKeyPresentsItsGrant(t *testing.T) {
	key, err := workleasev1.ExecutionID("work-1", 1, workleasev1.RouteBridge, 2)
	if err != nil {
		t.Fatal(err)
	}
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) { reportAnswer(w, key, workbridgev1.StatusRunning, "") })
	b := newBridge(t, srv, routedStates{st: testState("7"), held: true})
	if rep, err := b.Start(context.Background(), submitOutgoing(key)); err != nil || rep.Status != workstate.ExecutionRunning {
		t.Fatalf("start = %+v %v", rep, err)
	}
	body := fc.calls[0].body
	g, ok := body["routeGrant"].(map[string]any)
	if body["routeVersion"] != float64(workleasev1.RouteGrantVersion) || !ok || g["firstCounter"] != float64(1) {
		t.Fatalf("submit body %v", body)
	}
}

func TestStartOfRoutedKeyWithoutGrantIsNotSent(t *testing.T) {
	key, _ := workleasev1.ExecutionID("work-1", 1, workleasev1.RouteBridge, 2)
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) { reportAnswer(w, key, workbridgev1.StatusRunning, "") })
	for name, states := range map[string]StateLoader{
		"no grant":  routedStates{fixedStates: fixedStates{st: testState("7")}},
		"no routes": fixedStates{st: testState("7")},
	} {
		b := newBridge(t, srv, states)
		if _, err := b.Start(context.Background(), submitOutgoing(key)); err == nil {
			t.Fatalf("%s: a routed key was submitted", name)
		} else if name == "no grant" && !errors.Is(err, workstate.ErrNotAccepted) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if len(fc.calls) != 0 {
		t.Fatalf("Core got %d calls", len(fc.calls))
	}
}
