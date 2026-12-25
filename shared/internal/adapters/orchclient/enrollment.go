package orchclient

import (
	"context"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/operations"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/sharedv1"
)

// sharedError turns the wire code of a refused worker administration call into
// the domain error that names its cause. The wire error stays in the chain, so
// [wire.CodeOf] still reads the code. An unknown code is returned unchanged.
func sharedError(err error) error {
	var domain error
	switch wire.CodeOf(err) {
	case wire.CodeWorkerNotDisabled:
		domain = operations.ErrWorkerNotDisabled
	case wire.CodeWorkerInUse:
		domain = operations.ErrWorkerInUse
	case wire.CodeWorkerNotDeletable:
		domain = operations.ErrWorkerNotDeletable
	case wire.CodeWorkerNotEnrolled:
		domain = operations.ErrWorkerNotEnrolled
	case wire.CodeNoOtherWorker:
		domain = operations.ErrNoOtherWorker
	case wire.CodeWorkerDeleting:
		domain = operations.ErrWorkerDeleting
	case wire.CodeWorkerHasAccess:
		domain = operations.ErrWorkerHasAccess
	case wire.CodeNotFound:
		domain = operations.ErrWorkerNotFound
	case wire.CodeInvalidRequest:
		domain = operations.ErrInvalidArgument
	case wire.CodeInvalidState:
		// The worker is not in the state the step needs (a transfer, a job or a lease holds it): the
		// operation is not available now. Core presents it as operation_unavailable, not as internal.
		domain = operations.ErrUnavailable
	default:
		return err
	}
	// Two %w on the layer boundary: the domain error names the cause for errors.Is, the
	// wire error stays in the chain so wire.CodeOf still reads the code (STYLE-AND-DOCS).
	return fmt.Errorf("%w: %w", domain, err)
}

// EnrollSharedWorker sends the proof of a new machine's key. The transport
// must carry no operator assertion: the proof and the one-time token are the
// whole authorization of the enrollment route.
func (c *Client) EnrollSharedWorker(ctx context.Context, in sharedv1.EnrollRequest) (sharedv1.Worker, error) {
	in.Header = wire.V1()
	var out sharedv1.Worker
	if err := c.http.Post(ctx, sharedv1.EnrollPath, sharedv1.RouteClass, in, &out); err != nil {
		return sharedv1.Worker{}, sharedError(err)
	}
	return out, nil
}
