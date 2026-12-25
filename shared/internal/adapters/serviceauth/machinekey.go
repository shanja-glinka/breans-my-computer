package serviceauth

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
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
	Generation int64 `json:"generation"`
}

// keySigner signs the outbound pull protocol with one enrolled machine key. Its
// header and domain prefix separate the key families, so a proof of one family
// never verifies in another.
type keySigner struct {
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
	now := time.Now()
	payload, err := json.Marshal(keyClaims{ServiceClaims{Version: 1, Issuer: HostIssuer(s.hostID), Audience: AudienceOrchestrator, Route: route, Method: req.Method, Path: requestTarget(req), BodySHA256: bodyDigest(body), IssuedAt: now.Unix(), ExpiresAt: now.Add(machineTTL).Unix()}, s.generation})
	if err != nil {
		return err
	}
	sig := ed25519.Sign(s.key, append([]byte(s.domain), payload...))
	req.Header.Set(s.header, base64.RawURLEncoding.EncodeToString(payload)+"."+base64.RawURLEncoding.EncodeToString(sig))
	return nil
}

// keyVerifier checks dynamic machine keys of one family. A request without this
// family's header goes to fallback unless its HMAC assertion names a host of this
// family. A request with this family's header must prove by the key of a known
// host of this family; any other request is refused.
type keyVerifier struct {
	header   string
	domain   string
	peers    KeyPeerReader
	fallback interface {
		VerifyHTTP(string, http.Handler, ...string) http.Handler
	}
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
		if err != nil || !found || len(peer.PublicKey) != ed25519.PublicKeySize || !ed25519.Verify(peer.PublicKey, append([]byte(v.domain), payload...), sig) {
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
		if claims.Version != 1 || claims.Audience != AudienceOrchestrator || route != hostv1.RouteClass || claims.Route != route || claims.Method != r.Method || claims.Path != requestTarget(r) || !hmac.Equal([]byte(claims.BodySHA256), []byte(bodyDigest(body))) || claims.ExpiresAt < now || claims.IssuedAt > now+5 || claims.ExpiresAt-claims.IssuedAt > int64(machineTTL/time.Second) || claims.Generation != peer.Generation || (len(issuers) > 0 && !slices.Contains(issuers, claims.Issuer)) || (peer.State != "active" && !finishingRoute(r)) {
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
