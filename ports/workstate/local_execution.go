package workstate

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// LocalExecutionBroker is the protected host writer used by Workcore after
// recording each local execution intent. Calls may be retried with exact identity.
// The broker validates an incoming offer against its negotiated version.
// Polls and acknowledgements are matched against the version stored with the attempt.
type LocalExecutionBroker interface {
	Start(context.Context, workleasev1.StartRequest) (workleasev1.LocalState, error)
	Status(context.Context, workleasev1.StatusRequest) (workleasev1.LocalState, error)
	Cancel(context.Context, workleasev1.CancelRequest) (workleasev1.CancelResponse, error)
	WaitChanges(context.Context, workleasev1.WaitChangesRequest) (workleasev1.LocalState, error)
	StopFence(context.Context, workleasev1.StopFence) (workleasev1.ClosedAck, error)
	ProducerClose(context.Context, workleasev1.ProducerClose) (workleasev1.ProducerCloseAck, error)
	Steer(context.Context, workleasev1.SteerIntent) (workleasev1.SteerReceipt, error)
}
