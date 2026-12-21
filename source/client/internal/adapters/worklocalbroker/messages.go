package worklocalbroker

import "github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"

// bearerPrefix introduces the secret in the Authorization header.
const bearerPrefix = "Bearer "

// Request paths of the local lane.
const (
	pathStart     = "/v1/start"
	pathStatus    = "/v1/status"
	pathWait      = "/v1/wait"
	pathCancel    = "/v1/cancel"
	pathLease     = "/v1/lease"
	pathAssistant = "/v1/assistant"
)

// Answer codes of a refused request, carried as {"code": …}. A code names the cause and never the request data.
const (
	codeInvalid      = "invalid"
	codeTooLarge     = "too_large"
	codeUnauthorized = "unauthorized"
	codeForbidden    = "forbidden"
	codeMethod       = "method_not_allowed"
	codeNotFound     = "not_found"
	codeConflict     = "conflict"
	codeStale        = "stale"
	codeCapacity     = "capacity"
	codeUnavailable  = "unavailable"
)

// errorBody is the body of a refused request.
type errorBody struct {
	Code string `json:"code"`
}

// stateEnvelope is the answer of start, status and wait: the local state and the provider turn ID attested by the transport.
type stateEnvelope struct {
	State        workleasev1.LocalState `json:"state"`
	NativeTurnID string                 `json:"nativeTurnId"`
}

// leaseRequest asks the Host for the lease of one work scope.
type leaseRequest struct {
	Scope workleasev1.WorkScope `json:"scope"`
}

// leaseEnvelope is the answer of the lease request.
type leaseEnvelope struct {
	Lease workleasev1.Lease `json:"lease"`
}
