package worklocalbroker

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// Server time limits. A WaitChanges request lasts at most 20 seconds, so the write limit leaves room for it.
const (
	serverReadTimeout  = 10 * time.Second
	serverWriteTimeout = 45 * time.Second
	serverIdleTimeout  = 30 * time.Second
	serverHeaderBytes  = 16 << 10
	shutdownTimeout    = 5 * time.Second
)

var (
	// errBadAnswer reports a Ledger answer that does not belong to its request or that the lane cannot send.
	errBadAnswer = errors.New("worklocalbroker: ledger answer is invalid")
	// errTooLarge reports a body above MaxBodyBytes.
	errTooLarge = errors.New("worklocalbroker: body is larger than the limit")
)

// peerKey stores the peer of a connection in the context of its requests.
type peerKey struct{}

// peerInfo is the uid of a connection's peer, or the reason it could not be read.
type peerInfo struct {
	uid uint32
	err error
}

// Server is the Host side of the local lane. It answers the requests of one owner uid, and a request reaches
// the Ledger only after the peer, the secret and the request validation pass.
type Server struct {
	ledger Ledger
	secret []byte
	uid    uint32
	routes map[string]func(context.Context, []byte) (any, error)
}

// NewServer returns the Host side of the lane for the owner uid. It copies the secret and refuses a nil Ledger
// or a secret that is not SecretBytes long.
func NewServer(ledger Ledger, secret []byte, uid uint32) (*Server, error) {
	if ledger == nil {
		return nil, errors.New("worklocalbroker: the ledger is required")
	}
	if len(secret) != SecretBytes {
		return nil, ErrSecret
	}
	s := &Server{ledger: ledger, secret: bytes.Clone(secret), uid: uid}
	s.routes = map[string]func(context.Context, []byte) (any, error){
		pathStart:     s.start,
		pathStatus:    s.status,
		pathWait:      s.wait,
		pathCancel:    s.cancel,
		pathLease:     s.lease,
		pathAssistant: s.assistant,
	}
	return s, nil
}

// Serve answers requests on ln until ctx ends. It then closes the listener, waits for the requests in flight and
// returns nil.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{
		Handler:           http.HandlerFunc(s.serveHTTP),
		ConnContext:       connContext,
		ReadHeaderTimeout: serverReadTimeout,
		ReadTimeout:       serverReadTimeout,
		WriteTimeout:      serverWriteTimeout,
		IdleTimeout:       serverIdleTimeout,
		MaxHeaderBytes:    serverHeaderBytes,
		// Request data, paths and the secret never reach the server log; the caller sees only the answer codes.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	stop := context.AfterFunc(ctx, func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	})
	defer stop()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("worklocalbroker: serve local lane: %w", err)
	}
	return nil
}

// connContext records the peer uid of each connection before any of its requests is read.
func connContext(ctx context.Context, conn net.Conn) context.Context {
	uid, err := peerUIDOf(conn)
	return context.WithValue(ctx, peerKey{}, peerInfo{uid: uid, err: err})
}

// serveHTTP checks the peer, the secret and the route before it reads the body, so that an outsider never
// reaches the decoder or the Ledger.
func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.peerOwned(r) {
		writeCode(w, http.StatusForbidden, codeForbidden)
		return
	}
	if !s.authenticated(r) {
		writeCode(w, http.StatusUnauthorized, codeUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		writeCode(w, http.StatusMethodNotAllowed, codeMethod)
		return
	}
	route, ok := s.routes[r.URL.Path]
	if !ok {
		writeCode(w, http.StatusNotFound, codeNotFound)
		return
	}
	body, err := readBody(w, r)
	if err != nil {
		status, code := failure(err)
		writeCode(w, status, code)
		return
	}
	answer, err := route(r.Context(), body)
	if err != nil {
		status, code := failure(err)
		writeCode(w, status, code)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// peerOwned reports whether the connection of r belongs to the owner uid. A connection without a recorded peer
// is refused.
func (s *Server) peerOwned(r *http.Request) bool {
	info, ok := r.Context().Value(peerKey{}).(peerInfo)
	if !ok {
		return false
	}
	return checkPeer(s.uid, func() (uint32, error) { return info.uid, info.err }) == nil
}

// authenticated compares the bearer secret of r with the lane secret in constant time.
func (s *Server) authenticated(r *http.Request) bool {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
	if !ok {
		return false
	}
	got, err := base64.StdEncoding.DecodeString(token)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, s.secret) == 1
}

// start decodes and validates an offer before the Ledger sees it.
func (s *Server) start(ctx context.Context, body []byte) (any, error) {
	var req workleasev1.StartRequest
	if err := workleasev1.Decode(bytes.NewReader(body), &req); err != nil {
		return nil, workleasev1.ErrInvalid
	}
	st, err := s.ledger.Accept(ctx, req)
	return stateAnswer(st, err)
}

// status decodes and validates a status lookup before the Ledger sees it.
func (s *Server) status(ctx context.Context, body []byte) (any, error) {
	var req workleasev1.StatusRequest
	if err := workleasev1.Decode(bytes.NewReader(body), &req); err != nil {
		return nil, workleasev1.ErrInvalid
	}
	st, err := s.ledger.Status(ctx, req)
	return stateAnswer(st, err)
}

// wait decodes and validates a bounded wait before the Ledger sees it.
func (s *Server) wait(ctx context.Context, body []byte) (any, error) {
	var req workleasev1.WaitChangesRequest
	if err := workleasev1.Decode(bytes.NewReader(body), &req); err != nil {
		return nil, workleasev1.ErrInvalid
	}
	st, err := s.ledger.WaitChanges(ctx, req)
	return stateAnswer(st, err)
}

// cancel decodes and validates a cancel request before the Ledger sees it.
func (s *Server) cancel(ctx context.Context, body []byte) (any, error) {
	var req workleasev1.CancelRequest
	if err := workleasev1.Decode(bytes.NewReader(body), &req); err != nil {
		return nil, workleasev1.ErrInvalid
	}
	resp, err := s.ledger.Cancel(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp.Validate() != nil {
		return nil, errBadAnswer
	}
	return resp, nil
}

// lease strictly decodes the scope before the Ledger sees it and refuses a lease of another scope.
func (s *Server) lease(ctx context.Context, body []byte) (any, error) {
	var req leaseRequest
	if err := workleasev1.StrictJSON(body, &req); err != nil || !req.Scope.Valid() {
		return nil, workleasev1.ErrInvalid
	}
	lease, err := s.ledger.Lease(ctx, req.Scope)
	if err != nil {
		return nil, err
	}
	if lease.Grant.Scope != req.Scope {
		return nil, errBadAnswer
	}
	return leaseEnvelope{Lease: lease}, nil
}

// assistant decodes and validates one relay request before the Ledger sees it. Only the ok answer of this request reaches the caller;
// a refusal of the neighbour is its code, and an answer that belongs to another request is refused as unavailable.
func (s *Server) assistant(ctx context.Context, body []byte) (any, error) {
	var req workconvv1.AssistantRelayRequest
	if err := workleasev1.StrictJSON(body, &req); err != nil || req.Validate() != nil {
		return nil, workleasev1.ErrInvalid
	}
	resp, err := s.ledger.AssistantRelay(ctx, req)
	if err != nil {
		return nil, err
	}
	if !resp.Matches(req) {
		return nil, errBadAnswer
	}
	if resp.Outcome != workconvv1.AssistantRelayOK {
		return nil, relayRefusal(resp.Outcome)
	}
	return resp, nil
}

// stateAnswer turns a Ledger state into the answer body, or passes the Ledger error on.
func stateAnswer(st State, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	env, err := st.envelope()
	if err != nil {
		return nil, err
	}
	return env, nil
}

// envelope checks that the state is valid and that its transport turn ID agrees with the state.
func (s State) envelope() (stateEnvelope, error) {
	if s.State.Validate() != nil || s.State.NativeTurnID != s.NativeTurnID {
		return stateEnvelope{}, errBadAnswer
	}
	return stateEnvelope(s), nil
}

// readBody reads the body up to MaxBodyBytes.
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
	body, err := io.ReadAll(r.Body)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return nil, errTooLarge
	case err != nil:
		return nil, workleasev1.ErrInvalid
	}
	return body, nil
}

// failure maps a request or Ledger error to its status and answer code. Only these codes leave the Host.
func failure(err error) (status int, answer string) {
	switch {
	case errors.Is(err, ErrInvalid), errors.Is(err, workleasev1.ErrInvalid):
		return http.StatusBadRequest, codeInvalid
	case errors.Is(err, errTooLarge):
		return http.StatusRequestEntityTooLarge, codeTooLarge
	case errors.Is(err, ErrConflict):
		return http.StatusConflict, codeConflict
	case errors.Is(err, ErrStale):
		return http.StatusConflict, codeStale
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound, codeNotFound
	case errors.Is(err, ErrCapacity):
		return http.StatusServiceUnavailable, codeCapacity
	case errors.Is(err, ErrForbidden):
		return http.StatusForbidden, codeForbidden
	default:
		return http.StatusServiceUnavailable, codeUnavailable
	}
}

// relayRefusal is the lane error of a neighbour's refusal outcome. Forbidden, conflict and invalid keep their codes; any other
// outcome is unavailable.
func relayRefusal(outcome string) error {
	switch outcome {
	case workconvv1.AssistantRelayForbidden:
		return ErrForbidden
	case workconvv1.AssistantRelayConflict:
		return ErrConflict
	case workconvv1.AssistantRelayInvalid:
		return ErrInvalid
	}
	return ErrUnavailable
}

// writeCode writes a refused request with its answer code.
func writeCode(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, errorBody{Code: code})
}

// writeJSON writes body as JSON with status.
func writeJSON(w http.ResponseWriter, status int, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		status = http.StatusServiceUnavailable
		raw = []byte(`{"code":"unavailable"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
