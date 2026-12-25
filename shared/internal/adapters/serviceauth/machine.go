package serviceauth

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/plannerv1"
)

// Machine issuers and audiences of IMPL-044 service-to-service calls.
// Hosts use HostIssuer(<hostId>).
const (
	// MachineHeader carries a machine assertion; it never carries a browser
	// actor and is distinct from [Header].
	MachineHeader = "X-Breans-Service"

	IssuerCore         = wire.ServiceCore
	IssuerMessenger    = wire.ServiceMessenger
	IssuerOrchestrator = wire.ServiceOrchestrator
	// IssuerPlanner identifies Planner on its private Messenger routes.
	IssuerPlanner    = plannerv1.ServicePlanner
	hostIssuerPrefix = wire.HostIssuerPrefix

	AudienceCore         = wire.ServiceCore
	AudienceMessenger    = wire.ServiceMessenger
	AudienceOrchestrator = wire.ServiceOrchestrator

	machineTTL = 60 * time.Second
)

// HostIssuer returns the issuer of one host worker.
func HostIssuer(hostID string) string { return hostIssuerPrefix + hostID }

// HostID returns the host id of a host issuer, or "" for other issuers.
func HostID(issuer string) string {
	if id, ok := strings.CutPrefix(issuer, hostIssuerPrefix); ok {
		return id
	}
	return ""
}

// ServiceClaims is the v1 machine assertion without a browser actor:
// issuer and audience name services, Route is the contract route class
// (e.g. "admission"), lifetime is at most 60 seconds. Method, Path and
// BodySHA256 bind the assertion to one request, so it cannot be replayed
// against another route or with another body.
type ServiceClaims struct {
	Version    int    `json:"v"`
	Issuer     string `json:"iss"`
	Audience   string `json:"aud"`
	Route      string `json:"route"`
	Method     string `json:"m"`
	Path       string `json:"p"`
	BodySHA256 string `json:"b"`
	IssuedAt   int64  `json:"iat"`
	ExpiresAt  int64  `json:"exp"`
}

// maxMachineBody bounds the body a machine assertion may cover.
const maxMachineBody = 4 << 20

func bodyDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func requestTarget(r *http.Request) string {
	if r.URL.RawQuery == "" {
		return r.URL.Path
	}
	return r.URL.Path + "?" + r.URL.RawQuery
}

// MachineSigner signs outgoing calls of one caller→callee pair with that
// pair's key (e.g. MESSENGER_CORE_KEY). It is safe for concurrent use.
type MachineSigner struct {
	key              []byte
	issuer, audience string
	now              func() time.Time
}

// NewMachineSigner rejects keys shorter than 32 bytes and empty names.
func NewMachineSigner(key []byte, issuer, audience string) (*MachineSigner, error) {
	if len(key) < 32 || issuer == "" || audience == "" {
		return nil, ErrInvalidAssertion
	}
	return &MachineSigner{key: append([]byte(nil), key...), issuer: issuer, audience: audience, now: time.Now}, nil
}

// Issue signs a fresh assertion for route bound to method, target (path
// and query) and body.
func (s *MachineSigner) Issue(route, method, target string, body []byte) (string, error) {
	return s.issueDigest(route, method, target, bodyDigest(body))
}

// SignWorkRunProof signs the caller's domain-separated Work run claims with
// the same Core-to-Orchestrator peer key used for the enclosing machine request.
func (s *MachineSigner) SignWorkRunProof(claims []byte) (string, error) {
	if s.issuer != IssuerCore || s.audience != AudienceOrchestrator {
		return "", ErrInvalidAssertion
	}
	return hex.EncodeToString(mac(s.key, claims)), nil
}

// VerifyPeerReceipt reports whether proof is the receipt the callee of this signer's pair signed over claims with the same pair
// key (IMPL-083 phase 5 W06: Messenger's acknowledgement of a Work publication batch). The receipt domain names the direction callee to
// caller, so neither a request assertion nor a Work run proof verifies as a receipt.
func (s *MachineSigner) VerifyPeerReceipt(claims []byte, proof string) bool {
	if len(claims) == 0 || len(proof) != sha256.Size*2 {
		return false
	}
	signature, err := hex.DecodeString(proof)
	return err == nil && hmac.Equal(signature, mac(s.key, peerReceipt(s.audience, s.issuer, claims)))
}

// issueDigest signs an assertion whose body digest claim is digest, already in the claim's form.
func (s *MachineSigner) issueDigest(route, method, target, digest string) (string, error) {
	if route == "" || method == "" || target == "" {
		return "", ErrInvalidAssertion
	}
	now := s.now()
	payload, err := json.Marshal(ServiceClaims{
		Version: 1, Issuer: s.issuer, Audience: s.audience, Route: route,
		Method: method, Path: target, BodySHA256: digest,
		IssuedAt: now.Unix(), ExpiresAt: now.Add(machineTTL).Unix(),
	})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(mac(s.key, payload)), nil
}

// Sign sets [MachineHeader] on req for route, covering its method, path,
// query and body. The body is read through GetBody (set by
// http.NewRequest for in-memory bodies) or buffered and restored.
func (s *MachineSigner) Sign(req *http.Request, route string) error {
	body, err := peekBody(req)
	if err != nil {
		return err
	}
	token, err := s.Issue(route, req.Method, requestTarget(req), body)
	if err != nil {
		return err
	}
	req.Header.Set(MachineHeader, token)
	return nil
}

func peekBody(req *http.Request) ([]byte, error) {
	switch {
	case req.Body == nil || req.Body == http.NoBody:
		return nil, nil
	case req.GetBody != nil:
		rc, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		defer rc.Close() //nolint:errcheck // in-memory copy
		return io.ReadAll(io.LimitReader(rc, maxMachineBody+1))
	default:
		body, err := io.ReadAll(io.LimitReader(req.Body, maxMachineBody+1))
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		return body, nil
	}
}

// MachinePeer is one accepted caller of a service and its pair key.
type MachinePeer struct {
	Issuer string
	Key    []byte
}

// MachineVerifier checks incoming machine assertions of one audience from
// a fixed set of peers, each with its own key, so a compromised key of
// one caller never authenticates another. It is safe for concurrent use.
type MachineVerifier struct {
	audience string
	keys     map[string][]byte
	now      func() time.Time
}

// NewMachineVerifier requires at least one peer with a 32-byte key.
func NewMachineVerifier(audience string, peers ...MachinePeer) (*MachineVerifier, error) {
	if audience == "" || len(peers) == 0 {
		return nil, ErrInvalidAssertion
	}
	keys := make(map[string][]byte, len(peers))
	for _, p := range peers {
		if p.Issuer == "" || len(p.Key) < 32 {
			return nil, ErrInvalidAssertion
		}
		keys[p.Issuer] = append([]byte(nil), p.Key...)
	}
	return &MachineVerifier{audience: audience, keys: keys, now: time.Now}, nil
}

// Verify checks signature with the issuer's pair key, audience, route,
// age and the request binding (method, target, body). When issuers is
// non-empty the issuer must be one of them.
func (v *MachineVerifier) Verify(assertion, route, method, target string, body []byte, issuers ...string) (ServiceClaims, error) {
	claims, err := v.verifyEnvelope(assertion, route, method, target, issuers)
	if err != nil {
		return ServiceClaims{}, err
	}
	if !hmac.Equal([]byte(claims.BodySHA256), []byte(bodyDigest(body))) {
		return ServiceClaims{}, ErrInvalidAssertion
	}
	return claims, nil
}

// VerifyWorkRunProof verifies the detached Core proof for an authenticated
// routed request. The caller still checks the exact claimed body and route.
func (v *MachineVerifier) VerifyWorkRunProof(claims []byte, proof string) bool {
	key, present := v.keys[IssuerCore]
	if !present || v.audience != AudienceOrchestrator || len(proof) != sha256.Size*2 {
		return false
	}
	signature, err := hex.DecodeString(proof)
	return err == nil && hmac.Equal(signature, mac(key, claims))
}

// SignPeerReceipt signs claims of a receipt this service returns to the peer issuer with that peer's pair key, in the receipt
// domain [MachineSigner.VerifyPeerReceipt] checks. An unknown peer or empty claims are refused.
func (v *MachineVerifier) SignPeerReceipt(issuer string, claims []byte) (string, error) {
	key, present := v.keys[issuer]
	if !present || len(claims) == 0 {
		return "", ErrInvalidAssertion
	}
	return hex.EncodeToString(mac(key, peerReceipt(v.audience, issuer, claims))), nil
}

// peerReceipt is the payload of a receipt from the service from to the caller to: a domain no JSON assertion and no Work run
// claim starts with, the direction, and the claims.
func peerReceipt(from, to string, claims []byte) []byte {
	out := make([]byte, 0, len(claims)+len(from)+len(to)+32)
	out = append(out, "breans-peer-receipt-v1:"...)
	out = append(out, from...)
	out = append(out, '>')
	out = append(out, to...)
	out = append(out, ':')
	return append(out, claims...)
}

// verifyEnvelope checks everything [MachineVerifier.Verify] checks except the body digest: the signature with the issuer's
// pair key, the audience, the route, the age and the binding to the method and the target. The caller decides what the body
// digest claim must equal.
func (v *MachineVerifier) verifyEnvelope(assertion, route, method, target string, issuers []string) (ServiceClaims, error) {
	encoded, sig, ok := strings.Cut(assertion, ".")
	if !ok {
		return ServiceClaims{}, ErrInvalidAssertion
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(payload) > 2048 {
		return ServiceClaims{}, ErrInvalidAssertion
	}
	provided, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return ServiceClaims{}, ErrInvalidAssertion
	}
	var claims ServiceClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ServiceClaims{}, ErrInvalidAssertion
	}
	key, known := v.keys[claims.Issuer]
	if !known || !hmac.Equal(provided, mac(key, payload)) {
		return ServiceClaims{}, ErrInvalidAssertion
	}
	now := v.now().Unix()
	if claims.Version != 1 || claims.Audience != v.audience || claims.Route != route || route == "" ||
		claims.Method != method || claims.Path != target ||
		claims.ExpiresAt < now || claims.IssuedAt > now+5 || claims.ExpiresAt-claims.IssuedAt > int64(machineTTL/time.Second) ||
		(len(issuers) > 0 && !slices.Contains(issuers, claims.Issuer)) {
		return ServiceClaims{}, ErrInvalidAssertion
	}
	return claims, nil
}

type machineKey struct{}

// VerifyHTTP serves next only for a valid machine assertion of route from
// one of issuers (any configured peer when empty). It strips the assertion,
// cookies and authorization headers from the handler request; a failure is
// 401 without detail.
func (v *MachineVerifier) VerifyHTTP(route string, next http.Handler, issuers ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body []byte
		if r.Body != nil {
			var err error
			body, err = io.ReadAll(io.LimitReader(r.Body, maxMachineBody+1))
			if err != nil || len(body) > maxMachineBody {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
		}
		claims, err := v.Verify(r.Header.Get(MachineHeader), route, r.Method, requestTarget(r), body, issuers...)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"v":1,"code":"unauthenticated"}`))
			return
		}
		clone := r.Clone(context.WithValue(r.Context(), machineKey{}, claims))
		clone.Body = io.NopCloser(bytes.NewReader(body))
		for _, h := range []string{MachineHeader, Header, ActorKeyHeader, "Cookie", "Authorization"} {
			clone.Header.Del(h)
		}
		next.ServeHTTP(w, clone)
	})
}

// MachineFromContext returns claims installed by [MachineVerifier.VerifyHTTP].
func MachineFromContext(ctx context.Context) (ServiceClaims, bool) {
	c, ok := ctx.Value(machineKey{}).(ServiceClaims)
	return c, ok
}

func mac(key, payload []byte) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write([]byte("breans-machine-v1:"))
	_, _ = m.Write(payload)
	return m.Sum(nil)
}
