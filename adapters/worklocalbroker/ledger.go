package worklocalbroker

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// SecretBytes is the length of the bearer secret that authenticates Workcore to the Host socket (IMPL-083 phase 4 §4.2).
const SecretBytes = 32

// MaxBodyBytes bounds one request or answer body on the local lane (IMPL-083 phase 4 §4.2).
const MaxBodyBytes = 1 << 20

// Sentinel errors. The Host Ledger returns them, and the Workcore client receives the same errors for the
// matching answer codes.
var (
	// ErrConflict reports that the attempt already holds a different request under the same key.
	ErrConflict = errors.New("worklocalbroker: conflict")
	// ErrStale reports that the request was issued for an older generation of the attempt.
	ErrStale = errors.New("worklocalbroker: stale")
	// ErrNotFound reports that the Ledger holds no attempt for the request.
	ErrNotFound = errors.New("worklocalbroker: not found")
	// ErrCapacity reports that the Host has no free slot for the request now.
	ErrCapacity = errors.New("worklocalbroker: capacity")
	// ErrForbidden reports that a neighbour refused the relay for its scope, binding or context. It is never an ok answer.
	ErrForbidden = errors.New("worklocalbroker: forbidden")
	// ErrInvalid reports a request that the lane refuses before the Ledger, or that the Ledger rejects as invalid.
	ErrInvalid = errors.New("worklocalbroker: invalid request")
	// ErrUnauthorized reports a caller that is not the owner uid of the socket or that lacks the secret.
	ErrUnauthorized = errors.New("worklocalbroker: unauthorized")
	// ErrUnavailable reports that the lane or the Ledger could not answer. The outcome is then unknown, and the
	// caller repeats the same operation with the same key.
	ErrUnavailable = errors.New("worklocalbroker: unavailable")
	// ErrBadResponse reports an answer that does not strictly decode or does not belong to its request.
	ErrBadResponse = errors.New("worklocalbroker: answer does not match the request")
	// ErrSecret reports a secret that is not SecretBytes long.
	ErrSecret = errors.New("worklocalbroker: secret must be 32 bytes")
	// ErrInsecureDir reports a socket directory that is not a private directory of this user.
	ErrInsecureDir = errors.New("worklocalbroker: socket directory must be private to this user")
	// ErrNotSocket reports that the socket path holds a file that is not a socket. Such a file is never removed.
	ErrNotSocket = errors.New("worklocalbroker: socket path holds a file that is not a socket")
	// ErrSocketInUse reports that another process still serves the socket.
	ErrSocketInUse = errors.New("worklocalbroker: socket is served by another process")
	// ErrPathTooLong reports a socket path above the 100-byte limit of the local lane.
	ErrPathTooLong = errors.New("worklocalbroker: socket path is longer than 100 bytes")
)

// State is the Host answer to Start, Status and WaitChanges: the durable local state of one attempt and the
// provider turn ID that the broker confirmed for it.
type State struct {
	State        workleasev1.LocalState
	NativeTurnID string
}

// Ledger is the Host side of the attempt journal behind the local lane. The server calls it only with requests
// that passed the peer, secret and Validate checks.
type Ledger interface {
	Accept(ctx context.Context, req workleasev1.StartRequest) (State, error)
	Status(ctx context.Context, req workleasev1.StatusRequest) (State, error)
	WaitChanges(ctx context.Context, req workleasev1.WaitChangesRequest) (State, error)
	Cancel(ctx context.Context, req workleasev1.CancelRequest) (workleasev1.CancelResponse, error)
	Lease(ctx context.Context, scope workleasev1.WorkScope) (workleasev1.Lease, error)
	// AssistantRelay passes one representative relay of the work core to the neighbour. It returns only an ok answer that
	// matches the request; a refusal is its sentinel error.
	AssistantRelay(ctx context.Context, req workconvv1.AssistantRelayRequest) (workconvv1.AssistantRelayResponse, error)
}
