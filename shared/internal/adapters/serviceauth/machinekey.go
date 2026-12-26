package serviceauth

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
)

// KeyPeer is the current public machine authority of one host: its enrolled
// Ed25519 key, the generation that fences that key, and its state. Revoked
// records remain readable so that late receipts can still be checked.
type KeyPeer struct {
	PublicKey  []byte
	Generation int64
	State      string
}

// KeyPeerReader returns found=false only for hosts of another kind, which keep
// their own authentication; a lookup failure must return an error so that the
// request fails closed.
type KeyPeerReader func(context.Context, string) (peer KeyPeer, found bool, err error)

// keyClaims is the signed projection of one key-authenticated machine request.
type keyClaims struct {
	ServiceClaims
	Generation  int64               `json:"generation"`
	Nonce       []byte              `json:"nonce,omitempty"`
	Certificate *processCertificate `json:"certificate,omitempty"`
}

// keySigner signs the outbound pull protocol with one enrolled machine key. Its
// header and domain prefix separate the key families, so a proof of one family
// never verifies in another.
type keySigner struct {
	process    *shortProcess
	key        ed25519.PrivateKey
	hostID     string
	generation int64
	header     string
	domain     string
}

func newKeySigner(key ed25519.PrivateKey, hostID string, generation int64, header, domain string) (keySigner, error) {
	if len(key) != ed25519.PrivateKeySize || hostID == "" || generation < 1 {
		return keySigner{}, ErrInvalidAssertion
	}
	return keySigner{key: append(ed25519.PrivateKey(nil), key...), hostID: hostID, generation: generation, header: header, domain: domain}, nil
}

// Sign binds a short-lived assertion to exact route, target, bytes and machine generation.
func (s *keySigner) Sign(req *http.Request, route string) error {
	if route != hostv1.RouteClass {
		return ErrInvalidAssertion
	}
	body, err := peekBody(req)
	if err != nil {
		return err
	}
	if len(body) > maxMachineBody {
		return ErrInvalidAssertion
	}
	return s.signDigest(req, route, bodyDigest(body))
}

func (s *keySigner) signDigest(req *http.Request, route, digest string) error {
	now := time.Now()
	request := ServiceClaims{Version: 1, Issuer: HostIssuer(s.hostID), Audience: AudienceOrchestrator, Route: route, Method: req.Method, Path: requestTarget(req), BodySHA256: digest, IssuedAt: now.Unix(), ExpiresAt: now.Add(machineTTL).Unix()}
	claims := keyClaims{Generation: s.generation, ServiceClaims: request}
	key := s.key
	if s.header == PersonalMachineHeader {
		claims.Nonce = make([]byte, 24)
		if _, err := rand.Read(claims.Nonce); err != nil {
			return ErrInvalidAssertion
		}
		var err error
		key, claims.Certificate, err = s.process.authorize(s.hostID, s.generation, now)
		if err != nil {
			return err
		}
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return err
	}
	sig := ed25519.Sign(key, append([]byte(s.domain), payload...))
	req.Header.Set(s.header, base64.RawURLEncoding.EncodeToString(payload)+"."+base64.RawURLEncoding.EncodeToString(sig))
	return nil
}

// The machine authorizes only this random, memory-only signing key for a bounded
// time. Requests carry the certificate and are verified against the live registry.
type processCertificate struct {
	Host       string `json:"host"`
	Generation int64  `json:"generation"`
	Public     []byte `json:"public"`
	Issued     int64  `json:"issued"`
	Until      int64  `json:"until"`
	Proof      []byte `json:"proof,omitempty"`
}

const processTTL = 5 * time.Minute

func (c processCertificate) signingBytes() []byte {
	c.Proof = nil
	raw, _ := json.Marshal(c)
	return append([]byte("breans-personal-process-v1:"), raw...)
}

type shortProcess struct {
	mu          sync.Mutex
	load        func() (ed25519.PrivateKey, error)
	certificate *processCertificate
	key         ed25519.PrivateKey
}

func (p *shortProcess) authorize(host string, generation int64, now time.Time) (ed25519.PrivateKey, *processCertificate, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.certificate != nil && p.certificate.Until > now.Add(machineTTL).Unix() && p.certificate.Issued <= now.Unix() {
		return p.key, p.certificate, nil
	}
	machine, err := p.load()
	if err != nil || len(machine) != ed25519.PrivateKeySize {
		return nil, nil, ErrInvalidAssertion
	}
	defer clear(machine)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, ErrInvalidAssertion
	}
	cert := &processCertificate{Host: host, Generation: generation, Public: pub, Issued: now.Unix(), Until: now.Add(processTTL).Unix()}
	cert.Proof = ed25519.Sign(machine, cert.signingBytes())
	p.key, p.certificate = key, cert
	return key, cert, nil
}

// keyVerifier checks dynamic machine keys of one family. A request without this
// family's header goes to fallback unless its HMAC assertion names a host of this
// family. A request with this family's header must prove by the key of a known
// host of this family; any other request is refused.
type keyVerifier struct {
	claim    func(context.Context, string, []byte, int64, string, []byte) bool
	header   string
	domain   string
	peers    KeyPeerReader
	fallback interface {
		VerifyHTTP(string, http.Handler, ...string) http.Handler
	}
}

func (v *keyVerifier) verified(peer KeyPeer, c keyClaims, payload, sig []byte) bool {
	key := peer.PublicKey
	if len(key) != ed25519.PublicKeySize {
		return false
	}
	if v.header == PersonalMachineHeader {
		cert := c.Certificate
		if cert == nil || len(c.Nonce) != 24 || cert.Host != HostID(c.Issuer) || cert.Generation != c.Generation ||
			len(cert.Public) != ed25519.PublicKeySize || cert.Issued <= 0 || cert.Issued > c.IssuedAt || cert.Until <= cert.Issued ||
			cert.Until-cert.Issued > int64(processTTL/time.Second) || cert.Until < c.ExpiresAt || c.ExpiresAt <= c.IssuedAt ||
			!ed25519.Verify(key, cert.signingBytes(), cert.Proof) {
			return false
		}
		key = cert.Public
	}
	return ed25519.Verify(key, append([]byte(v.domain), payload...), sig)
}

func (v *keyVerifier) fresh(ctx context.Context, host string, peer KeyPeer, c keyClaims) bool {
	return v.header != PersonalMachineHeader || (v.claim != nil && v.claim(ctx, host, peer.PublicKey, peer.Generation, peer.State, c.Nonce))
}

func decodeKeyAssertion(assertion string) (claims keyClaims, payload, provided []byte, err error) {
	encoded, sig, ok := strings.Cut(assertion, ".")
	if !ok {
		return keyClaims{}, nil, nil, ErrInvalidAssertion
	}
	payload, err = base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(payload) > 2048 {
		return keyClaims{}, nil, nil, ErrInvalidAssertion
	}
	provided, err = base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return keyClaims{}, nil, nil, ErrInvalidAssertion
	}
	if json.Unmarshal(payload, &claims) != nil {
		return keyClaims{}, nil, nil, ErrInvalidAssertion
	}
	return claims, payload, provided, nil
}

// finishingRoute reports the only routes a machine whose key is not active may
// use: receipts and heartbeats, so that it can report and learn of cancellation.
func finishingRoute(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/internal/v1/attempts/") && (strings.HasSuffix(r.URL.Path, ":heartbeat") || strings.HasSuffix(r.URL.Path, "/receipts"))
}

// delegates reports whether a request without this family's header belongs to
// the fallback chain. It does not when the host named by an HMAC assertion is a
// host of this family: such a host proves only with its own key. A lookup
// failure, or a family without a registry, refuses.
func (v *keyVerifier) delegates(r *http.Request) (bool, error) {
	if v.peers == nil {
		return false, nil
	}
	claims, _, _, err := decodeKeyAssertion(r.Header.Get(MachineHeader))
	if err != nil {
		return true, nil
	}
	hostID := HostID(claims.Issuer)
	if hostID == "" {
		return true, nil
	}
	_, found, err := v.peers(r.Context(), hostID)
	if err != nil {
		return false, err
	}
	return !found, nil
}

// VerifyHTTP authenticates proof before the existing host/job/fence checks.
// A request without this family's header goes to the fallback chain unless it
// names a host of this family. A request with this family's header must prove
// by the key of a known host; an unknown host or a bad proof is refused. Drained
// keys can finish receipts and learn cancellation, but cannot obtain new input.
func (v *keyVerifier) VerifyHTTP(route string, next http.Handler, issuers ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertion := r.Header.Get(v.header)
		if assertion == "" {
			delegated, err := v.delegates(r)
			if err != nil || !delegated || v.fallback == nil {
				keyUnauthorized(w)
				return
			}
			v.fallback.VerifyHTTP(route, next, issuers...).ServeHTTP(w, r)
			return
		}
		claims, payload, sig, err := decodeKeyAssertion(assertion)
		if err != nil {
			keyUnauthorized(w)
			return
		}
		hostID := HostID(claims.Issuer)
		if hostID == "" || v.peers == nil {
			keyUnauthorized(w)
			return
		}
		peer, found, err := v.peers(r.Context(), hostID)
		if err != nil || !found || !v.verified(peer, claims, payload, sig) {
			keyUnauthorized(w)
			return
		}
		var body []byte
		if r.Body != nil {
			body, err = io.ReadAll(io.LimitReader(r.Body, maxMachineBody+1))
		}
		if err != nil || len(body) > maxMachineBody {
			keyUnauthorized(w)
			return
		}
		now := time.Now().Unix()
		if claims.Version != 1 || claims.Audience != AudienceOrchestrator || route != hostv1.RouteClass || claims.Route != route || claims.Method != r.Method || claims.Path != requestTarget(r) || !hmac.Equal([]byte(claims.BodySHA256), []byte(bodyDigest(body))) || claims.ExpiresAt < now || claims.IssuedAt > now+5 || claims.ExpiresAt-claims.IssuedAt > int64(machineTTL/time.Second) || claims.Generation != peer.Generation || (len(issuers) > 0 && !slices.Contains(issuers, claims.Issuer)) || (peer.State != "active" && !finishingRoute(r)) || !v.fresh(r.Context(), hostID, peer, claims) {
			keyUnauthorized(w)
			return
		}
		clone := r.Clone(context.WithValue(context.WithValue(r.Context(), machineKey{}, claims.ServiceClaims), keyFamilyKey{}, v.header))
		clone.Body = io.NopCloser(bytes.NewReader(body))
		for _, header := range []string{v.header, MachineHeader, Header, ActorKeyHeader, "Cookie", "Authorization", PersonalMachineHeader, SharedMachineHeader} {
			clone.Header.Del(header)
		}
		next.ServeHTTP(w, clone)
	})
}

// keyFamilyKey carries the header of the key family that proved a request.
type keyFamilyKey struct{}

// SharedMachineFromContext reports whether the request was proved by the key of a shared
// connected worker, the only credential family whose attachments the Orchestrator reads for the
// host (a personal machine is told apart by its authority, the static host by its HMAC proof).
func SharedMachineFromContext(ctx context.Context) bool {
	header, _ := ctx.Value(keyFamilyKey{}).(string)
	return header == SharedMachineHeader
}

func keyUnauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"v":1,"code":"unauthenticated"}`))
}
