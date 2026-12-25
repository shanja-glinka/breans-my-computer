package worksqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

var _ workstate.BridgeRoutes = (*Store)(nil)

// WorkRouteEpoch returns the route epoch of the Work's assistant scope, and false when Workcore holds no route of it.
func (s *Store) WorkRouteEpoch(ctx context.Context, workID string) (epoch int64, routed bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT route_epoch FROM assistant_work WHERE work_id = ?`, workID).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return epoch, true, nil
}

// SaveBridgeGrant records a Bridge grant under the Work's assistant scope, as SaveAssistantGrant does for the local lane.
func (s *Store) SaveBridgeGrant(ctx context.Context, grant workleasev1.RouteGrant) error {
	if grant.Route != workleasev1.RouteBridge {
		return workleasev1.ErrInvalid
	}
	return s.SaveAssistantGrant(ctx, grant)
}

// BridgeKeys returns up to n unused run keys of the Bridge grants of the epoch, in counter order. A key is used once an attempt of
// the Work carries it; a key past the highest used one is free, so a slot reserved and not scheduled is offered again.
func (s *Store) BridgeKeys(ctx context.Context, workID string, epoch int64, n int) ([]string, error) {
	if n <= 0 {
		return nil, nil
	}
	grants, err := s.bridgeGrants(ctx, workID, epoch)
	if err != nil || len(grants) == 0 {
		return nil, err
	}
	used, err := s.highestBridgeCounter(ctx, workID, epoch)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, n)
	for _, g := range grants {
		for c := max(g.FirstCounter, used+1); c <= g.LastCounter && len(keys) < n; c++ {
			id, err := workleasev1.ExecutionID(workID, epoch, workleasev1.RouteBridge, c)
			if err != nil {
				return nil, err
			}
			keys = append(keys, id)
		}
	}
	return keys, nil
}

// BridgeGrantOf returns the stored Bridge grant whose range holds the run key.
func (s *Store) BridgeGrantOf(ctx context.Context, workID, executionID string) (workleasev1.RouteGrant, bool, error) {
	epoch, route, ok := workleasev1.ExecutionEpoch(executionID)
	if !ok || route != workleasev1.RouteBridge {
		return workleasev1.RouteGrant{}, false, nil
	}
	grants, err := s.bridgeGrants(ctx, workID, epoch)
	if err != nil {
		return workleasev1.RouteGrant{}, false, err
	}
	for _, g := range grants {
		if g.Contains(executionID) {
			return g, true, nil
		}
	}
	return workleasev1.RouteGrant{}, false, nil
}

// bridgeGrants reads the Bridge grants of the epoch in counter order; a stored grant of another Work or lane is refused.
func (s *Store) bridgeGrants(ctx context.Context, workID string, epoch int64) ([]workleasev1.RouteGrant, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT grant_body FROM assistant_routes WHERE work_id = ? AND route_epoch = ? AND lane = ?
		ORDER BY first_counter`, workID, epoch, string(workleasev1.RouteBridge))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []workleasev1.RouteGrant
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var g workleasev1.RouteGrant
		if err := json.Unmarshal(body, &g); err != nil || !g.Valid() || g.Route != workleasev1.RouteBridge ||
			g.Scope.WorkID != workID || g.Scope.RouteEpoch != epoch {
			return nil, ErrAssistantScope
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// highestBridgeCounter returns the highest counter of a Bridge run key of the epoch an attempt of the Work carries, or 0.
func (s *Store) highestBridgeCounter(ctx context.Context, workID string, epoch int64) (int64, error) {
	prefix, err := workleasev1.ExecutionID(workID, epoch, workleasev1.RouteBridge, 1)
	if err != nil {
		return 0, err
	}
	prefix = strings.TrimSuffix(prefix, "1")
	rows, err := s.db.QueryContext(ctx, `SELECT execution_request_id FROM attempts WHERE work_id = ? AND substr(execution_request_id, 1, ?) = ?`,
		workID, len(prefix), prefix)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	var highest int64
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return 0, err
		}
		if c, err := strconv.ParseInt(strings.TrimPrefix(id, prefix), 10, 64); err == nil && c > highest {
			highest = c
		}
	}
	return highest, rows.Err()
}
