package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// assemblyClient fetches the assembly revision of the owner of this host from Core (route work:assembly), signing the
// call as this host like the work bridge does. The body names the revision only: the owner comes from the signature.
type assemblyClient struct {
	client *machinehttp.Client
	host   string
}

var _ workruntime.AssemblySource = (*assemblyClient)(nil)

// Assembly returns the revision asked for the work workID (IMPL-071, D-138). workID is the work the computer registers or
// updates with the revision, and empty when it asks for no work; Core takes the take-over role of its answer from that
// work's frozen cooperator prompt. A refusal of Core that will not change on a retry, such as forbidden, not found or an
// invalid revision, is a *workstate.RefusedError with its code; a transport failure or a server error is returned as it
// is.
func (c *assemblyClient) Assembly(ctx context.Context, workID, revision string) (workbridgev1.AssemblyResponse, error) {
	req := workbridgev1.HostAssemblyRequest{Header: wire.V1(), Revision: revision, WorkID: workID}
	var resp workbridgev1.AssemblyResponse
	path := fmt.Sprintf(workbridgev1.HostAssemblyPathFormat, url.PathEscape(c.host))
	if err := c.client.Post(ctx, path, hostv1.RouteClass, req, &resp); err != nil {
		if _, transport := errors.AsType[*machinehttp.UnavailableError](err); transport {
			return workbridgev1.AssemblyResponse{}, err
		}
		if we, ok := errors.AsType[*wire.Error](err); ok {
			switch we.Code {
			case wire.CodeUnauthenticated, wire.CodeForbidden, wire.CodeNotApproved, wire.CodeInvalidRequest, wire.CodeNotFound:
				return workbridgev1.AssemblyResponse{}, &workstate.RefusedError{Reason: string(we.Code)}
			}
		}
		return workbridgev1.AssemblyResponse{}, fmt.Errorf("fetch assembly revision: %w", err)
	}
	return resp, nil
}

// workPolicySource provides Core's current audience and role command decisions.
type workPolicySource interface {
	workruntime.ExchangeAudience
	workruntime.TrialDecisions
	workruntime.RoleCommandConsent
}

// workPolicyClient shares the signed connection for Work policy lookups.
type workPolicyClient struct {
	workruntime.RoleCommandConsent
	client *machinehttp.Client
	host   string
}

var _ workPolicySource = (*workPolicyClient)(nil)

// ExchangeAudience returns Core's answer for every work asked, in its order. A refusal of Core that will not change on a retry (forbidden, not
// found, an invalid body) is a *workstate.RefusedError with its code; a transport failure, a server error or an answer that does not name the
// works asked is returned as an error, and the exchange waits.
func (c *workPolicyClient) ExchangeAudience(ctx context.Context, workIDs ...string) ([]workbridgev1.ExchangeAudience, error) {
	return c.queryAudience(ctx, workbridgev1.ExchangeAudienceBody{WorkIDs: workIDs})
}

// TrialDecision reads the decision for one trial over the authenticated Work policy channel.
func (c *workPolicyClient) TrialDecision(ctx context.Context, id string, ref workbridgev1.TrialRef) (string, error) {
	answers, err := c.queryAudience(ctx, workbridgev1.ExchangeAudienceBody{WorkIDs: []string{id}, Trial: &ref})
	if err != nil {
		return "", err
	}
	return answers[0].TrialDecision, nil
}

func (c *workPolicyClient) queryAudience(ctx context.Context, body workbridgev1.ExchangeAudienceBody) ([]workbridgev1.ExchangeAudience, error) {
	workIDs := body.WorkIDs
	req := workbridgev1.HostExchangeAudienceRequest{Header: wire.V1(), ExchangeAudienceBody: body}
	var resp workbridgev1.ExchangeAudienceResponse
	path := fmt.Sprintf(workbridgev1.HostExchangeAudiencePathFormat, url.PathEscape(c.host))
	if err := c.client.Post(ctx, path, hostv1.RouteClass, req, &resp); err != nil {
		if _, transport := errors.AsType[*machinehttp.UnavailableError](err); transport {
			return nil, err
		}
		if we, ok := errors.AsType[*wire.Error](err); ok {
			switch we.Code {
			case wire.CodeUnauthenticated, wire.CodeForbidden, wire.CodeNotApproved, wire.CodeInvalidRequest, wire.CodeNotFound:
				return nil, &workstate.RefusedError{Reason: string(we.Code)}
			}
		}
		return nil, fmt.Errorf("ask the exchange audience: %w", err)
	}
	if len(resp.Works) != len(workIDs) {
		return nil, errors.New("ask the exchange audience: the answer names other works")
	}
	for i, w := range resp.Works {
		if w.WorkID != workIDs[i] {
			return nil, errors.New("ask the exchange audience: the answer names other works")
		}
	}
	return resp.Works, nil
}
