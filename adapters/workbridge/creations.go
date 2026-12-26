package workbridge

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// Poster is the signed machine transport of the host; platform/machinehttp.Client implements it.
type Poster interface {
	Post(ctx context.Context, path, route string, in, out any) error
}

// HostCreations is the client the work core of a computer uses for the creations Core asked of it (IMPL-067 B5): it
// polls them and reports a failed one over the signed host routes of the Orchestrator, which forwards each call to
// Core with the authority of the verified host. The success of a creation is the registration of the work with its
// attempt, which the work bridge sends, so there is no call for it. It is safe for concurrent use.
type HostCreations struct {
	http Poster
	host string
}

var (
	_ ports.WorkCreationFeed     = (*HostCreations)(nil)
	_ ports.WorkCreationReporter = (*HostCreations)(nil)
)

// NewHostCreations wires the client to the signed transport of the host with the id host.
func NewHostCreations(http Poster, host string) (*HostCreations, error) {
	if http == nil || host == "" {
		return nil, errors.New("host creations client needs a transport and the host id it signs as")
	}
	return &HostCreations{http: http, host: host}, nil
}

// PollCreations asks for the pending creations of this host, at most limit (up to workbridgev1.MaxCreationsPerPoll).
// Core leases each attempt, so an attempt can come again after its lease. An answer beyond the poll, an attempt with no
// work, number or revision, or the same attempt twice is unavailable.
func (c *HostCreations) PollCreations(ctx context.Context, limit int) ([]ports.WorkCreation, error) {
	if limit <= 0 || limit > workbridgev1.MaxCreationsPerPoll {
		return nil, fmt.Errorf("creation poll limit %d is outside 1 to %d", limit, workbridgev1.MaxCreationsPerPoll)
	}
	body := workbridgev1.CreationsBody{Limit: limit}
	req := workbridgev1.HostCreationsRequest{Header: wire.V1(), CreationsBody: body}
	var out workbridgev1.CreationsResponse
	if err := c.http.Post(ctx, c.path(workbridgev1.HostCreationsPathFormat), hostv1.RouteClass, req, &out); err != nil {
		return nil, fmt.Errorf("poll creations: %w", err)
	}
	if len(out.Creations) > limit {
		return nil, wire.NewError(wire.CodeUnavailable, "creations answer beyond the poll")
	}
	type key struct {
		work    string
		attempt int64
	}
	seen := make(map[key]bool, len(out.Creations))
	got := make([]ports.WorkCreation, 0, len(out.Creations))
	for _, cr := range out.Creations {
		k := key{cr.WorkID, cr.Attempt}
		if cr.WorkID == "" || cr.Attempt <= 0 || cr.AssemblyRevisionID == "" || seen[k] {
			return nil, wire.NewError(wire.CodeUnavailable, "creations answer has a malformed attempt")
		}
		seen[k] = true
		if len(cr.Capabilities) > workbridgev1.MaxCapabilities || len(cr.RequiredProviders) > workbridgev1.MaxCapabilities || len(cr.LoggedInProviders) > workbridgev1.MaxCapabilities {
			return nil, wire.NewError(wire.CodeUnavailable, "creations answer has too many capabilities or providers")
		}
		got = append(got, ports.WorkCreation{
			WorkID: cr.WorkID, Attempt: cr.Attempt, AssemblyRevisionID: cr.AssemblyRevisionID, ContainerID: cr.ContainerID, OwnerID: cr.OwnerID,
			CapabilitiesKnown: cr.CapabilitiesKnown, Capabilities: slices.Clone(cr.Capabilities),
			LoginKnown: cr.LoginKnown, RequiredProviders: slices.Clone(cr.RequiredProviders), LoggedInProviders: slices.Clone(cr.LoggedInProviders),
			NoCooperation: cr.Cooperation != nil && !*cr.Cooperation, ContinueFromWorkID: cr.ContinueFromWorkID,
			ProjectFolder: folderOf(cr.ProjectFolder), WantStack: cr.WantStack,
		})
	}
	return got, nil
}

// folderOf is the folder the creation asks this computer to prepare; the zero value when it asks for none.
func folderOf(f *workbridgev1.ProjectFolder) workbridgev1.ProjectFolder {
	if f == nil {
		return workbridgev1.ProjectFolder{}
	}
	return *f
}

// FailCreation reports that the attempt cannot succeed on this computer. An attempt Core has closed already (the code
// creation_closed) returns an error that matches ports.ErrCreationClosed; any other failure keeps its wire code, so
// the caller reports again.
func (c *HostCreations) FailCreation(ctx context.Context, workID string, attempt int64, code string) error {
	body := workbridgev1.CreationFailBody{WorkID: workID, Attempt: attempt, Code: code}
	req := workbridgev1.HostCreationFailRequest{Header: wire.V1(), CreationFailBody: body}
	var out workbridgev1.CreationFailResponse
	if err := c.http.Post(ctx, c.path(workbridgev1.HostCreationFailPathFormat), hostv1.RouteClass, req, &out); err != nil {
		if we, ok := errors.AsType[*wire.Error](err); ok && we.Code == workbridgev1.CodeCreationClosed {
			return fmt.Errorf("fail creation of work %q: %w", workID, ports.ErrCreationClosed)
		}
		return fmt.Errorf("fail creation of work %q: %w", workID, err)
	}
	if out.WorkID != workID || out.Attempt != attempt {
		return wire.NewError(wire.CodeUnavailable, "creation failure answer for another attempt")
	}
	return nil
}

// path formats a host route for this host.
func (c *HostCreations) path(format string) string {
	return fmt.Sprintf(format, url.PathEscape(c.host))
}
