package worklocalbroker

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// errConfig reports a client with a secret that is not SecretBytes long or without a positive timeout.
var errConfig = errors.New("worklocalbroker: client needs a 32-byte secret and a positive timeout")

// Client is the Workcore side of the local lane. It sends each request to the Host socket with the shared secret
// and accepts an answer only when it belongs to its request.
type Client struct {
	secret  []byte
	timeout time.Duration
	http    *http.Client
}

// NewClient returns a client of the Host socket at socketPath. Each request gets timeout, and a WaitChanges
// request adds its own wait to it. NewClient copies the secret.
func NewClient(socketPath string, secret []byte, timeout time.Duration) *Client {
	var dialer net.Dialer
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		// One request per connection: the Host checks the peer of every connection before it reads a body.
		DisableKeepAlives: true,
	}
	return &Client{secret: bytes.Clone(secret), timeout: timeout, http: &http.Client{Transport: tr}}
}

// Start offers one journaled input to the Host and returns the state of its attempt.
func (c *Client) Start(ctx context.Context, req workleasev1.StartRequest) (State, error) {
	if err := req.Validate(); err != nil {
		return State{}, invalidRequest(pathStart)
	}
	st, err := c.state(ctx, pathStart, c.timeout, req)
	if err != nil {
		return State{}, err
	}
	pinned := workleasev1.StatusRequest{Header: req.Header, Attempt: req.Attempt, LocalVersion: req.LocalVersion}
	if !st.State.MatchesStatus(pinned) {
		return State{}, badAnswer(pathStart)
	}
	return st, nil
}

// Status returns the last durable state of an exact local attempt.
func (c *Client) Status(ctx context.Context, req workleasev1.StatusRequest) (State, error) {
	if err := req.Validate(); err != nil {
		return State{}, invalidRequest(pathStatus)
	}
	st, err := c.state(ctx, pathStatus, c.timeout, req)
	if err != nil {
		return State{}, err
	}
	if !st.State.MatchesStatus(req) {
		return State{}, badAnswer(pathStatus)
	}
	return st, nil
}

// WaitChanges returns the state of an attempt once it moved past the observed version, or after the bounded wait.
func (c *Client) WaitChanges(ctx context.Context, req workleasev1.WaitChangesRequest) (State, error) {
	if err := req.Validate(); err != nil {
		return State{}, invalidRequest(pathWait)
	}
	timeout := c.timeout + time.Duration(req.WaitMS)*time.Millisecond
	st, err := c.state(ctx, pathWait, timeout, req)
	if err != nil {
		return State{}, err
	}
	if !st.State.MatchesWait(req) {
		return State{}, badAnswer(pathWait)
	}
	return st, nil
}

// Cancel withdraws one attempt and returns the receipt of exactly this cancel request.
func (c *Client) Cancel(ctx context.Context, req workleasev1.CancelRequest) (workleasev1.CancelResponse, error) {
	if err := req.Validate(); err != nil {
		return workleasev1.CancelResponse{}, invalidRequest(pathCancel)
	}
	raw, err := c.post(ctx, pathCancel, c.timeout, req)
	if err != nil {
		return workleasev1.CancelResponse{}, err
	}
	var resp workleasev1.CancelResponse
	if err := workleasev1.Decode(bytes.NewReader(raw), &resp); err != nil {
		return workleasev1.CancelResponse{}, badAnswer(pathCancel)
	}
	if !resp.Matches(req) {
		return workleasev1.CancelResponse{}, badAnswer(pathCancel)
	}
	return resp, nil
}

// Lease returns the lease of one work scope. Lease has no exported Validate, so the client checks the identity
// and the local grant of the answer; the signature of the lease is verified by its owner.
func (c *Client) Lease(ctx context.Context, scope workleasev1.WorkScope) (workleasev1.Lease, error) {
	if !scope.Valid() {
		return workleasev1.Lease{}, invalidRequest(pathLease)
	}
	raw, err := c.post(ctx, pathLease, c.timeout, leaseRequest{Scope: scope})
	if err != nil {
		return workleasev1.Lease{}, err
	}
	var env leaseEnvelope
	if err := workleasev1.StrictJSON(raw, &env); err != nil {
		return workleasev1.Lease{}, badAnswer(pathLease)
	}
	l := env.Lease
	if l.Grant.Scope != scope || l.Grant.Route != workleasev1.RouteLocal || !l.Grant.Valid() ||
		!l.Host.Valid() || !workleasev1.ValidIDs(l.LeaseID, l.ProducerSlotID) {
		return workleasev1.Lease{}, badAnswer(pathLease)
	}
	return l, nil
}

// AssistantRelay sends one relay of the work core to the neighbour through the host and returns the ok answer that belongs to the
// request. A refused relay is its sentinel error, and no refusal is ever returned as an answer.
func (c *Client) AssistantRelay(ctx context.Context, req workconvv1.AssistantRelayRequest) (workconvv1.AssistantRelayResponse, error) {
	if err := req.Validate(); err != nil {
		return workconvv1.AssistantRelayResponse{}, invalidRequest(pathAssistant)
	}
	raw, err := c.post(ctx, pathAssistant, c.timeout, req)
	if err != nil {
		return workconvv1.AssistantRelayResponse{}, err
	}
	var resp workconvv1.AssistantRelayResponse
	if err := workleasev1.StrictJSON(raw, &resp); err != nil {
		return workconvv1.AssistantRelayResponse{}, badAnswer(pathAssistant)
	}
	if !resp.Matches(req) {
		return workconvv1.AssistantRelayResponse{}, badAnswer(pathAssistant)
	}
	if resp.Outcome != workconvv1.AssistantRelayOK {
		return workconvv1.AssistantRelayResponse{}, fmt.Errorf("worklocalbroker: %s: %w", pathAssistant, relayRefusal(resp.Outcome))
	}
	return resp, nil
}

// state posts a request whose answer is a local state, and checks that the answer decodes strictly.
func (c *Client) state(ctx context.Context, path string, timeout time.Duration, in any) (State, error) {
	raw, err := c.post(ctx, path, timeout, in)
	if err != nil {
		return State{}, err
	}
	var env stateEnvelope
	if err := workleasev1.StrictJSON(raw, &env); err != nil {
		return State{}, badAnswer(path)
	}
	if env.State.Validate() != nil || env.State.NativeTurnID != env.NativeTurnID {
		return State{}, badAnswer(path)
	}
	return State(env), nil
}

// post sends one request and returns the body of a 200 answer. A refused request maps its status and answer code
// to a sentinel error. A transport failure is ErrUnavailable and names neither the path nor the secret.
func (c *Client) post(ctx context.Context, path string, timeout time.Duration, in any) ([]byte, error) {
	if len(c.secret) != SecretBytes || c.timeout <= 0 {
		return nil, errConfig
	}
	body, err := json.Marshal(in)
	if err != nil {
		return nil, invalidRequest(path)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://workcore"+path, bytes.NewReader(body))
	if err != nil {
		return nil, invalidRequest(path)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", bearerPrefix+base64.StdEncoding.EncodeToString(c.secret))
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("worklocalbroker: %s: %w: %s", path, ErrUnavailable, transportKind(err))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("worklocalbroker: %s: %w: read", path, ErrUnavailable)
	}
	if len(raw) > MaxBodyBytes {
		return nil, badAnswer(path)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, refusal(path, resp.StatusCode, raw)
	}
	return raw, nil
}

// refusal maps a refused request to the sentinel error of its status and answer code.
func refusal(path string, status int, raw []byte) error {
	var body errorBody
	code := ""
	if err := workleasev1.StrictJSON(raw, &body); err == nil {
		code = body.Code
	}
	sentinel := ErrUnavailable
	switch {
	case status == http.StatusConflict && code == codeStale:
		sentinel = ErrStale
	case status == http.StatusConflict:
		sentinel = ErrConflict
	case status == http.StatusNotFound:
		sentinel = ErrNotFound
	case status == http.StatusServiceUnavailable && code == codeCapacity:
		sentinel = ErrCapacity
	case status == http.StatusForbidden && code == codeForbidden && path == pathAssistant:
		// On the relay path a forbidden answer names the neighbour's refusal of the scope. A foreign peer gets the same code here
		// and reads as the same refusal; nothing is written in either case.
		sentinel = ErrForbidden
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		sentinel = ErrUnauthorized
	case status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge:
		sentinel = ErrInvalid
	}
	return fmt.Errorf("worklocalbroker: %s answered %d: %w", path, status, sentinel)
}

// transportKind names the class of a transport failure without the address it failed on.
func transportKind(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "transport"
	}
}

// invalidRequest names a request that the lane refuses before it is sent.
func invalidRequest(path string) error {
	return fmt.Errorf("worklocalbroker: %s: %w", path, ErrInvalid)
}

// badAnswer names an answer that does not decode strictly or does not belong to its request.
func badAnswer(path string) error {
	return fmt.Errorf("worklocalbroker: %s: %w", path, ErrBadResponse)
}
