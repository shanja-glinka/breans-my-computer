package machinehttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/propagation"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// MaxBody bounds request and response bodies of machine calls.
const MaxBody = 4 << 20

// Signer sets the machine assertion of route on an outgoing request.
type Signer interface {
	Sign(req *http.Request, route string) error
}

// Client calls one peer service. It is safe for concurrent use.
type Client struct {
	base   string
	http   *http.Client
	signer Signer
}

// NewClient builds a client for baseURL with a request timeout.
func NewClient(baseURL string, timeout time.Duration, signer Signer) *Client {
	// One peer receives bursts of concurrent calls (C5): keeping more idle
	// connections avoids a new dial per call, which overflowed the listen
	// backlog at 250 simultaneous submits with the default of two.
	transport := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // DefaultTransport is always *http.Transport
	transport.MaxIdleConnsPerHost = 64
	return &Client{base: baseURL, http: &http.Client{Timeout: timeout, Transport: transport}, signer: signer}
}

// WithoutRedirects pins requests to the configured peer. The copy reuses the
// existing transport and leaves other users of the original client unchanged.
func (c *Client) WithoutRedirects() *Client {
	peer := *c
	httpClient := *c.http
	httpClient.CheckRedirect = refuseRedirect
	peer.http = &httpClient
	return &peer
}

// Post sends in to path under route and decodes a 2xx body into out (nil
// to ignore). A non-2xx answer returns *wire.Error; a transport failure or
// undecodable answer returns a wire error with [wire.CodeUnavailable]
// wrapping the cause, so callers can tell refusal from unknown outcome.
func (c *Client) Post(ctx context.Context, path, route string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build %s: %w", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req, route, out)
}

// PostWithin is [Client.Post] with its own request timeout instead of the client's: a route whose
// work legitimately outlasts a plain machine call (an SSH step on a worker's machine) waits
// for timeout, the other routes keep the short bound. The connection pool is shared.
func (c *Client) PostWithin(ctx context.Context, path, route string, timeout time.Duration, in, out any) error {
	slow := *c.http
	slow.Timeout = timeout
	long := &Client{base: c.base, http: &slow, signer: c.signer}
	return long.Post(ctx, path, route, in, out)
}

// Get fetches path under route and decodes a 2xx body into out.
func (c *Client) Get(ctx context.Context, path, route string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, http.NoBody)
	if err != nil {
		return fmt.Errorf("build %s: %w", path, err)
	}
	return c.do(req, route, out)
}

// UnavailableError wraps a transport cause under [wire.CodeUnavailable]:
// the outcome of the call is unknown, not refused.
type UnavailableError struct {
	Wire  *wire.Error
	Cause error
}

// Error implements error.
func (e *UnavailableError) Error() string { return e.Wire.Error() }

// Unwrap exposes both the wire error and the cause.
func (e *UnavailableError) Unwrap() []error { return []error{e.Wire, e.Cause} }

func unavailable(cause error) error {
	return &UnavailableError{Wire: wire.NewError(wire.CodeUnavailable, cause.Error()), Cause: cause}
}

// injectTrace writes the W3C traceparent of the request context into its
// headers, so the callee continues the caller's trace. Signing covers the
// method, path, body and route only, so the header does not touch it.
func injectTrace(req *http.Request) {
	// The context's trace is the one authority: a traceparent the caller put among the headers is replaced, never sent beside it
	// (IMPL-083 review F21).
	req.Header.Del("Traceparent")
	req.Header.Del("Tracestate")
	propagation.TraceContext{}.Inject(req.Context(), propagation.HeaderCarrier(req.Header))
}

func (c *Client) do(req *http.Request, route string, out any) error {
	injectTrace(req)
	if err := c.signer.Sign(req, route); err != nil {
		return fmt.Errorf("sign %s: %w", req.URL.Path, err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody))
	if err != nil {
		return unavailable(err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var we wire.Error
		if json.Unmarshal(raw, &we) != nil || we.Code == "" {
			return unavailable(fmt.Errorf("%s: %w", req.URL.Path, &StatusError{Status: resp.StatusCode}))
		}
		return &we
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return unavailable(fmt.Errorf("decode %s: %w", req.URL.Path, err))
	}
	if v, ok := out.(wire.Versioned); ok {
		return wire.CheckVersion(v.ContractVersion())
	}
	return nil
}

// Decode reads a bounded JSON body into dst and checks its contract
// version. Errors are *wire.Error ready for [WriteError].
func Decode(r *http.Request, dst wire.Versioned) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, MaxBody)).Decode(dst); err != nil {
		return wire.NewError(wire.CodeInvalidRequest, "malformed json")
	}
	return wire.CheckVersion(dst.ContractVersion())
}

// DecodeWhole reads one complete bounded JSON message. Unlike Decode, it
// rejects trailing data and never passes just a prefix to a custom decoder.
func DecodeWhole(r *http.Request, dst wire.Versioned, limit int64) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || int64(len(raw)) > limit || json.Unmarshal(raw, dst) != nil {
		return wire.NewError(wire.CodeInvalidRequest, "malformed json")
	}
	if bounded, ok := dst.(interface{ MachineBodyLimit() int64 }); ok {
		if bound := bounded.MachineBodyLimit(); bound > 0 && int64(len(raw)) > bound {
			return wire.NewError(wire.CodeInvalidRequest, "malformed json")
		}
	}
	return wire.CheckVersion(dst.ContractVersion())
}

// WriteJSON writes v with status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError writes err as a versioned wire error. Errors that are not
// wire errors become 500 internal without detail; the cause of an internal
// answer goes to the [FailureRecorder] behind w for the log of the request.
func WriteError(w http.ResponseWriter, err error) {
	var we *wire.Error
	if !errors.As(err, &we) {
		we = wire.NewError(wire.CodeInternal, "")
	}
	out := *we
	out.V = wire.Version
	if out.Code == wire.CodeInternal {
		out.Message = ""
		recordFailure(w, err)
	}
	if out.RetryAfterMs > 0 {
		w.Header().Set("Retry-After", fmt.Sprint((out.RetryAfterMs+999)/1000))
	}
	WriteJSON(w, Status(out.Code), &out)
}

// Status maps a wire code to its HTTP status.
func Status(code wire.Code) int {
	switch code {
	case wire.CodeInvalidRequest, wire.CodeUnsupportedContract, wire.CodeWorkerProfileDepth:
		return http.StatusBadRequest
	case wire.CodeUnauthenticated:
		return http.StatusUnauthorized
	case wire.CodeForbidden, wire.CodeNotApproved:
		return http.StatusForbidden
	case workconvv1.CodeOnlyOwner:
		return http.StatusForbidden
	case wire.CodeNotFound:
		return http.StatusNotFound
	case wire.CodeIdempotencyConflict, wire.CodeInvalidState, wire.CodePermitHeld, wire.CodePermitDenied,
		wire.CodeMediaAttached, wire.CodeBindingConflict, wire.CodeStaleFence, wire.CodeAgentDisabled, wire.CodeAgentSessionUnknown,
		wire.CodeStaleAuthorityEpoch, wire.CodeTaskNotCancellable, worksessionv1.CodeUnavailable,
		wire.CodeWorkerNotDisabled, wire.CodeWorkerInUse, wire.CodeWorkerNotDeletable, wire.CodeWorkerNotEnrolled, wire.CodeNoOtherWorker,
		wire.CodeWorkerDeleting, wire.CodeWorkerHasAccess,
		wire.CodeWorkerProfileVersionConflict, wire.CodeWorkerProfileCycle, wire.CodeWorkerProfileInUse,
		wire.CodeWorkerProfileUnavailable, wire.CodeWorkerProfileSecretMissing, wire.CodeWorkerProfileSecretConflict,
		wire.CodeWorkerProfileDigestMismatch, workbridgev1.CodeBindingMismatch, workbridgev1.CodeBoundElsewhere,
		workbridgev1.CodeCreationClosed, workbridgev1.CodeCreationRequired, workconvv1.CodeHostOutdated, workconvv1.CodeTeamAckRequired,
		workfilesv1.CodeConflict, workconvv1.CodeWorkReadSnapshotStale:
		return http.StatusConflict
	case workfilesv1.CodeNotYet:
		return http.StatusNotFound
	case workfilesv1.CodeTooLarge:
		return http.StatusRequestEntityTooLarge
	case workfilesv1.CodeMismatch, workfilesv1.CodeLimit, workfilesv1.CodeUnsupportedType:
		return http.StatusUnprocessableEntity
	case wire.CodeMessageRateLimited:
		return http.StatusTooManyRequests
	case wire.CodeQuotaUnavailable, wire.CodeAgentUnavailable, wire.CodeResourceUnavailable,
		wire.CodeOwnKeyMissing, wire.CodeOwnKeyLimit, wire.CodeOwnComputerOffline, wire.CodeOwnComputerUnavailable, wire.CodeOwnComputerRejected, wire.CodeOwnComputerConsent,
		wire.CodeGroupOwnerOnly, wire.CodeInputTooLarge, wire.CodeSSHFailure:
		return http.StatusUnprocessableEntity
	case wire.CodeAdmissionUnavailable, wire.CodeUnavailable, wire.CodeSecretsUnavailable, workfilesv1.CodeBusy:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}
