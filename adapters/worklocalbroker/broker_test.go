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
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// fakeLedger answers from fixed values and counts the calls that reach it.
type fakeLedger struct {
	calls  atomic.Int32
	err    error
	tamper bool
	lease  func(workleasev1.WorkScope) workleasev1.Lease
	relay  func(workconvv1.AssistantRelayRequest) (workconvv1.AssistantRelayResponse, error)
}

func newFakeLedger() *fakeLedger {
	return &fakeLedger{lease: testLease}
}

func (l *fakeLedger) Accept(_ context.Context, req workleasev1.StartRequest) (State, error) {
	l.calls.Add(1)
	if l.err != nil {
		return State{}, l.err
	}
	return State{State: localState(req.Header, req.Attempt, req.LocalVersion)}, nil
}

func (l *fakeLedger) Status(_ context.Context, req workleasev1.StatusRequest) (State, error) {
	l.calls.Add(1)
	if l.err != nil {
		return State{}, l.err
	}
	st := localState(req.Header, req.Attempt, req.LocalVersion)
	if l.tamper {
		st.LeaseID = "other-lease"
	}
	return State{State: st}, nil
}

func (l *fakeLedger) WaitChanges(_ context.Context, req workleasev1.WaitChangesRequest) (State, error) {
	l.calls.Add(1)
	if l.err != nil {
		return State{}, l.err
	}
	return State{State: localState(req.Header, req.Attempt, req.LocalVersion)}, nil
}

func (l *fakeLedger) Cancel(_ context.Context, req workleasev1.CancelRequest) (workleasev1.CancelResponse, error) {
	l.calls.Add(1)
	if l.err != nil {
		return workleasev1.CancelResponse{}, l.err
	}
	digest, err := workleasev1.DigestOf(req)
	if err != nil {
		return workleasev1.CancelResponse{}, err
	}
	return workleasev1.CancelResponse{
		LocalState:   localState(req.Header, req.Attempt, req.LocalVersion),
		OperationID:  req.OperationID,
		CancelEpoch:  req.CancelEpoch,
		CancelDigest: digest,
	}, nil
}

func (l *fakeLedger) Lease(_ context.Context, scope workleasev1.WorkScope) (workleasev1.Lease, error) {
	l.calls.Add(1)
	if l.err != nil {
		return workleasev1.Lease{}, l.err
	}
	return l.lease(scope), nil
}

// localState is the accepted state of an attempt, valid for LocalVersion 0.
func localState(h wire.Header, a workleasev1.Attempt, localVersion int) workleasev1.LocalState {
	return workleasev1.LocalState{Header: h, Attempt: a, Version: 1, Stage: workleasev1.Accepted, LocalVersion: localVersion}
}

func testScope() workleasev1.WorkScope {
	return workleasev1.WorkScope{
		OwnerID: "owner-1", WorkID: "work-1", ContainerID: "container-1", ConversationID: "conversation-1",
		BindingEpoch: 1, RouteEpoch: 1,
	}
}

func testParticipant() workleasev1.ParticipantGrant {
	return workleasev1.ParticipantGrant{
		ParticipantID: "participant-1", AgentID: "agent-1", AgentPolicyGeneration: 1, RoleRevision: "role-1",
		Executor: "codex", Model: "model-1", Effort: "high", ManifestDigest: workleasev1.Digest([]byte("manifest-1")),
	}
}

// testStart returns a start request that passes Validate with LocalVersion 0, which needs no payload or manifest.
func testStart(t *testing.T) workleasev1.StartRequest {
	t.Helper()
	scope := testScope()
	id, err := workleasev1.ExecutionID(scope.WorkID, 1, workleasev1.RouteLocal, 1)
	if err != nil {
		t.Fatal(err)
	}
	p := testParticipant()
	req := workleasev1.StartRequest{
		Header: wire.V1(),
		Scope:  scope, LeaseID: "lease-1", ExecutionRequestID: id, RequestDigest: workleasev1.Digest([]byte("request-1")),
		Grant: workleasev1.RouteGrant{
			Scope: scope, Route: workleasev1.RouteLocal, FirstCounter: 1, LastCounter: 4, Proof: "grant-proof-1",
		},
		TurnID: "turn-1", ItemID: "item-1", InputID: "input-1", WorkSeq: 1,
		Participant: p,
		Context: workleasev1.ContextKey{
			WorkID: scope.WorkID, ItemID: "item-1", ParticipantID: p.ParticipantID, PrincipalID: "principal-1",
			WorkspaceID: "workspace-1", ManifestDigest: p.ManifestDigest, Class: workleasev1.ScheduledAssignment,
		},
		TokenCap:    1000,
		ResourceIDs: []string{},
	}
	if err := req.Validate(); err != nil {
		t.Fatalf("fixture start request is invalid: %v", err)
	}
	return req
}

func testStatus(req workleasev1.StartRequest) workleasev1.StatusRequest {
	return workleasev1.StatusRequest{Header: wire.V1(), Attempt: req.Attempt, LocalVersion: req.LocalVersion}
}

// testLease returns a lease of scope that passes the identity checks of the client.
func testLease(scope workleasev1.WorkScope) workleasev1.Lease {
	return workleasev1.Lease{
		LeaseID:        "lease-1",
		ProducerSlotID: "slot-1",
		Host: workleasev1.HostScope{
			HostID: "host-1", BrokerInstance: "broker-1", PrincipalID: "principal-1", WorkerGeneration: 1,
			CredentialVersion: 1, HostPolicyGeneration: 1, ProviderScopeGeneration: 1,
		},
		Grant:        workleasev1.RouteGrant{Scope: scope, Route: workleasev1.RouteLocal, FirstCounter: 1, LastCounter: 4, Proof: "grant-proof-1"},
		Participants: []workleasev1.ParticipantGrant{testParticipant()},
		ResourceIDs:  []string{},
		Budget:       workleasev1.Budget{Turns: 4, Parallel: 2, Tokens: 4000, TokensPerTurn: 1000},
		IssuedAt:     time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC),
		ExpiresAt:    time.Date(2026, 12, 6, 12, 10, 0, 0, time.UTC),
		Proof:        "lease-proof-1",
	}
}

// shortDir returns a short temporary directory, because a socket path must stay below 100 bytes.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "wlb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// lane serves ledger on a private socket for uid and returns a client with the right secret, the socket path
// and the secret.
func lane(t *testing.T, ledger Ledger, uid uint32) (client *Client, path string, secret []byte) {
	t.Helper()
	base := shortDir(t)
	secret, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	ln, path, err := Listen(filepath.Join(base, "run"))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(ledger, secret, uid)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	return NewClient(path, secret, 5*time.Second), path, secret
}

// bearer formats the Authorization header of secret.
func bearer(secret []byte) string {
	return bearerPrefix + base64.StdEncoding.EncodeToString(secret)
}

// rawPost sends body to endpoint on the socket without the client checks and returns the status and the answer code.
func rawPost(socket, endpoint, authorization string, body []byte) (status int, answer string, err error) {
	var dialer net.Dialer
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	hc := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://workcore"+endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var got errorBody
	_ = json.Unmarshal(raw, &got)
	return resp.StatusCode, got.Code, nil
}

// mustJSON encodes v for a raw request.
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestLaneRoundTrip(t *testing.T) {
	ledger := newFakeLedger()
	client, _, _ := lane(t, ledger, uint32(os.Getuid()))
	ctx := context.Background()

	start := testStart(t)
	st, err := client.Start(ctx, start)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if st.State.Stage != workleasev1.Accepted || st.State.ExecutionRequestID != start.ExecutionRequestID {
		t.Fatalf("start state = %+v, want accepted state of the offered attempt", st.State)
	}
	status := testStatus(start)
	if _, err := client.Status(ctx, status); err != nil {
		t.Fatalf("status: %v", err)
	}
	wait := workleasev1.WaitChangesRequest{StatusRequest: status, AfterVersion: 0, WaitMS: 1000}
	if _, err := client.WaitChanges(ctx, wait); err != nil {
		t.Fatalf("wait: %v", err)
	}
	cancelReq := workleasev1.CancelRequest{StatusRequest: status, OperationID: "operation-1", CancelEpoch: 1}
	resp, err := client.Cancel(ctx, cancelReq)
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if resp.OperationID != "operation-1" || resp.CancelEpoch != 1 {
		t.Fatalf("cancel receipt = %+v, want the requested operation", resp)
	}
	lease, err := client.Lease(ctx, testScope())
	if err != nil {
		t.Fatalf("lease: %v", err)
	}
	if lease.LeaseID != "lease-1" || lease.Grant.Scope != testScope() {
		t.Fatalf("lease = %+v, want the lease of the requested scope", lease)
	}
	if got := ledger.calls.Load(); got != 5 {
		t.Fatalf("ledger calls = %d, want 5", got)
	}
}

func TestWrongSecretIsRefusedBeforeLedger(t *testing.T) {
	ledger := newFakeLedger()
	_, path, _ := lane(t, ledger, uint32(os.Getuid()))
	other, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient(path, other, 5*time.Second)
	_, err = client.Status(context.Background(), testStatus(testStart(t)))
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("status with wrong secret: %v, want ErrUnauthorized", err)
	}
	if got := ledger.calls.Load(); got != 0 {
		t.Fatalf("ledger calls = %d, want 0", got)
	}
}

func TestRefusedRawRequestsNeverReachLedger(t *testing.T) {
	ledger := newFakeLedger()
	_, path, secret := lane(t, ledger, uint32(os.Getuid()))
	other, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	valid := mustJSON(t, testStart(t))

	zeroSeq := testStart(t)
	zeroSeq.WorkSeq = 0
	nilResources := testStart(t)
	nilResources.ResourceIDs = nil

	var extra map[string]any
	if err := json.Unmarshal(valid, &extra); err != nil {
		t.Fatal(err)
	}
	extra["unexpected"] = 1
	withExtra := mustJSON(t, extra)

	cases := []struct {
		name   string
		auth   string
		body   []byte
		status int
		code   string
	}{
		{"missing secret", "", valid, http.StatusUnauthorized, codeUnauthorized},
		{"wrong secret", bearer(other), valid, http.StatusUnauthorized, codeUnauthorized},
		{"unknown field", bearer(secret), withExtra, http.StatusBadRequest, codeInvalid},
		{"invalid request", bearer(secret), mustJSON(t, zeroSeq), http.StatusBadRequest, codeInvalid},
		{"null list field", bearer(secret), mustJSON(t, nilResources), http.StatusBadRequest, codeInvalid},
		{"empty body", bearer(secret), []byte(""), http.StatusBadRequest, codeInvalid},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			status, code, err := rawPost(path, pathStart, c.auth, c.body)
			if err != nil {
				t.Fatalf("raw post: %v", err)
			}
			if status != c.status || code != c.code {
				t.Fatalf("answer = %d %q, want %d %q", status, code, c.status, c.code)
			}
		})
	}
	if got := ledger.calls.Load(); got != 0 {
		t.Fatalf("ledger calls = %d, want 0", got)
	}
}

func TestOversizedBodyIsRefusedBeforeLedger(t *testing.T) {
	ledger := newFakeLedger()
	_, path, secret := lane(t, ledger, uint32(os.Getuid()))
	body := append([]byte(`{"v":1,"pad":"`), bytes.Repeat([]byte("a"), MaxBodyBytes+1024)...)
	body = append(body, '"', '}')
	status, _, err := rawPost(path, pathStart, bearer(secret), body)
	// The server may close while the body is still being written; then only the refusal before the Ledger is checked.
	if err == nil && status != http.StatusRequestEntityTooLarge {
		t.Fatalf("answer = %d, want %d", status, http.StatusRequestEntityTooLarge)
	}
	if got := ledger.calls.Load(); got != 0 {
		t.Fatalf("ledger calls = %d, want 0", got)
	}
}

func TestClientRefusesInvalidRequestBeforeSending(t *testing.T) {
	ledger := newFakeLedger()
	client, _, _ := lane(t, ledger, uint32(os.Getuid()))
	bad := testStart(t)
	bad.WorkSeq = 0
	_, err := client.Start(context.Background(), bad)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("start with invalid request: %v, want ErrInvalid", err)
	}
	if got := ledger.calls.Load(); got != 0 {
		t.Fatalf("ledger calls = %d, want 0", got)
	}
}

func TestForeignPeerIsRefusedBeforeLedger(t *testing.T) {
	ledger := newFakeLedger()
	client, _, _ := lane(t, ledger, uint32(os.Getuid())+1)
	_, err := client.Status(context.Background(), testStatus(testStart(t)))
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("status from a foreign peer: %v, want ErrUnauthorized", err)
	}
	if got := ledger.calls.Load(); got != 0 {
		t.Fatalf("ledger calls = %d, want 0", got)
	}
}

func TestLedgerErrorsReachClientAsSentinels(t *testing.T) {
	cases := []struct {
		name      string
		ledgerErr error
		want      error
	}{
		{"conflict", fmt.Errorf("attempt: %w", ErrConflict), ErrConflict},
		{"stale", ErrStale, ErrStale},
		{"not found", ErrNotFound, ErrNotFound},
		{"capacity", ErrCapacity, ErrCapacity},
		{"other", errors.New("disk full at /private/path"), ErrUnavailable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ledger := newFakeLedger()
			ledger.err = c.ledgerErr
			client, _, _ := lane(t, ledger, uint32(os.Getuid()))
			_, err := client.Status(context.Background(), testStatus(testStart(t)))
			if !errors.Is(err, c.want) {
				t.Fatalf("status: %v, want %v", err, c.want)
			}
			if err != nil && strings.Contains(err.Error(), "private") {
				t.Fatalf("ledger text leaked into the client error: %v", err)
			}
		})
	}
}

func TestAnswerForAnotherAttemptIsRejected(t *testing.T) {
	ledger := newFakeLedger()
	ledger.tamper = true
	client, _, _ := lane(t, ledger, uint32(os.Getuid()))
	_, err := client.Status(context.Background(), testStatus(testStart(t)))
	if !errors.Is(err, ErrBadResponse) {
		t.Fatalf("status with a foreign answer: %v, want ErrBadResponse", err)
	}
}

func TestLeaseOfAnotherScopeIsNotDelivered(t *testing.T) {
	ledger := newFakeLedger()
	ledger.lease = func(workleasev1.WorkScope) workleasev1.Lease {
		other := testScope()
		other.WorkID = "work-2"
		return testLease(other)
	}
	client, _, _ := lane(t, ledger, uint32(os.Getuid()))
	_, err := client.Lease(context.Background(), testScope())
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("lease of another scope: %v, want ErrUnavailable", err)
	}
}

func TestNewServerRefusesBadConfiguration(t *testing.T) {
	if _, err := NewServer(newFakeLedger(), make([]byte, SecretBytes-1), 0); !errors.Is(err, ErrSecret) {
		t.Fatalf("short secret: %v, want ErrSecret", err)
	}
	if _, err := NewServer(nil, make([]byte, SecretBytes), 0); err == nil {
		t.Fatal("nil ledger was accepted")
	}
}
