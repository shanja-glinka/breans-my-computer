package hostclient

import (
	"context"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// SyncWorkLease obtains the exact lease results and committed close receipts
// for this host. A missing endpoint or a generic response grants no authority.
func (c *Client) SyncWorkLease(ctx context.Context, in workleasev1.SyncRequest) (workleasev1.SyncResponse, error) {
	var out workleasev1.SyncResponse
	if in.Host.HostID != c.hostID || wire.CheckVersion(in.V) != nil || in.Validate() != nil {
		return out, workleasev1.ErrInvalid
	}
	path := fmt.Sprintf(workleasev1.HostSyncPathFormat, c.hostID)
	if err := c.http.Post(ctx, path, hostv1.RouteClass, in, &out); err != nil {
		return workleasev1.SyncResponse{}, err
	}
	if !out.Matches(in) {
		return workleasev1.SyncResponse{}, workleasev1.ErrInvalid
	}
	return out, nil
}

// WorkLeaseScope reads the current scope of this host's provider login for a broker instance. Only an answer for the
// same host, broker and worker generation is returned.
func (c *Client) WorkLeaseScope(ctx context.Context, in workleasev1.HostScopeRequest) (workleasev1.HostScopeResponse, error) {
	var out workleasev1.HostScopeResponse
	if in.HostID != c.hostID || wire.CheckVersion(in.V) != nil || in.Validate() != nil {
		return out, workleasev1.ErrInvalid
	}
	path := fmt.Sprintf(workleasev1.HostScopePathFormat, c.hostID)
	if err := c.http.Post(ctx, path, hostv1.RouteClass, in, &out); err != nil {
		return workleasev1.HostScopeResponse{}, err
	}
	if !out.Matches(in) {
		return workleasev1.HostScopeResponse{}, workleasev1.ErrInvalid
	}
	return out, nil
}

// SettleWorkLease returns the exact subset of historical reports committed by Core.
func (c *Client) SettleWorkLease(ctx context.Context, in workleasev1.SettleRequest) (workleasev1.SettleResponse, error) {
	var out workleasev1.SettleResponse
	if in.Host.HostID != c.hostID || wire.CheckVersion(in.V) != nil || in.Validate() != nil {
		return out, workleasev1.ErrInvalid
	}
	path := fmt.Sprintf(workleasev1.HostSettlePathFormat, c.hostID)
	if err := c.http.Post(ctx, path, hostv1.RouteClass, in, &out); err != nil {
		return workleasev1.SettleResponse{}, err
	}
	if !out.Matches(in) {
		return workleasev1.SettleResponse{}, workleasev1.ErrInvalid
	}
	return out, nil
}
