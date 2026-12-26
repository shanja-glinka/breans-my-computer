package workbridge

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

func TestRoleCommandDistinguishesTheMissingRouteFromAnUnknownWork(t *testing.T) {
	for _, kind := range []string{"allowed", "unknown work", "missing route", "missing provenance"} {
		t.Run(kind, func(t *testing.T) {
			body := workbridgev1.RoleCommandBody{WorkID: "work-1", RoleKey: "reviewer", Digest: strings.Repeat("d", 64)}
			srv, _ := newFakeCore(t, func(w http.ResponseWriter, c call) {
				if c.method != http.MethodPost || c.route != hostv1.RouteClass || c.path != "/internal/v1/hosts/host-1/work:role-command" ||
					c.body["workId"] != body.WorkID || c.body["roleKey"] != body.RoleKey || c.body["digest"] != body.Digest || len(c.body) != 4 {
					t.Errorf("unexpected signed request: %+v", c)
				}
				switch kind {
				case "allowed":
					machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RoleCommandResponse{Header: wire.V1(), Foreign: true, Decision: workbridgev1.RoleCommandAllowed})
				case "unknown work":
					machinehttp.WriteError(w, wire.NewError(wire.CodeNotFound, "unknown work"))
				case "missing route":
					http.Error(w, "404 page not found", http.StatusNotFound)
				case "missing provenance":
					machinehttp.WriteJSON(w, http.StatusOK, map[string]any{"v": wire.Version, "decision": workbridgev1.RoleCommandAllowed})
				}
			})
			response, err := newBridge(t, srv, fixedStates{}).RoleCommand(t.Context(), body)
			switch kind {
			case "allowed":
				if err != nil || !response.Foreign || response.Decision != workbridgev1.RoleCommandAllowed {
					t.Fatalf("allowed response: %+v, %v", response, err)
				}
			case "unknown work":
				we, ok := errors.AsType[*wire.Error](err)
				if !ok || we.Code != wire.CodeNotFound || errors.Is(err, workstate.ErrRoleCommandRouteMissing) {
					t.Fatalf("unknown work: %v", err)
				}
			case "missing route":
				if !errors.Is(err, workstate.ErrRoleCommandRouteMissing) {
					t.Fatalf("missing route: %v", err)
				}
			case "missing provenance":
				if err == nil || errors.Is(err, workstate.ErrRoleCommandRouteMissing) {
					t.Fatalf("incomplete decision: %+v, %v", response, err)
				}
			}
		})
	}
}
