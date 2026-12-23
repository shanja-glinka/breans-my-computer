package workstate

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// BridgeRoutes is the store side of the Bridge lane of a routed Work (IMPL-083 phase 4 L1). A Work is routed once Workcore holds a grant of
// any lane for it; its Bridge runs then take their keys from the Bridge grants Core signed for its current route epoch, never a random id.
type BridgeRoutes interface {
	// WorkRouteEpoch returns the route epoch of the Work, and false when Workcore holds no route of it.
	WorkRouteEpoch(ctx context.Context, workID string) (epoch int64, routed bool, err error)
	// BridgeKeys returns, in order, up to n run keys of the stored Bridge grants of the epoch that no attempt of the Work has used.
	BridgeKeys(ctx context.Context, workID string, epoch int64, n int) ([]string, error)
	// SaveBridgeGrant records a Bridge grant of the Work's route; another route of the Work is refused.
	SaveBridgeGrant(ctx context.Context, grant workleasev1.RouteGrant) error
	// BridgeGrantOf returns the stored Bridge grant that holds the run key of the Work, and false when none does.
	BridgeGrantOf(ctx context.Context, workID, executionID string) (workleasev1.RouteGrant, bool, error)
}
