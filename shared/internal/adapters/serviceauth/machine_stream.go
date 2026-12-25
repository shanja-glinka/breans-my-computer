package serviceauth

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
)

// The streaming machine calls (the bytes of a file of a Work) cannot put their body through [maxMachineBody] nor
// buffer it for the digest of the assertion. The assertion of such a call binds the method, the path and the query as every
// other one does, and its body digest claim is the sha256 the caller DECLARES for the body (a call without a body declares
// the digest of the empty body). The verifier checks the assertion from the headers alone, before one byte of the body is
// read; the handler hashes the bytes while it consumes them and refuses a body that does not reproduce the declared digest.

// SignStream sets [MachineHeader] on req for route, covering its method, path and query and declaring bodySHA256 (the 32 raw bytes
// of the sha256 of the body) as the digest of the body that follows. A nil or empty bodySHA256 declares the empty body. The body
// is never read.
func (s *MachineSigner) SignStream(req *http.Request, route string, bodySHA256 []byte) error {
	digest := bodyDigest(nil)
	if len(bodySHA256) > 0 {
		if len(bodySHA256) != sha256.Size {
			return ErrInvalidAssertion
		}
		digest = base64.RawURLEncoding.EncodeToString(bodySHA256)
	}
	token, err := s.issueDigest(route, req.Method, requestTarget(req), digest)
	if err != nil {
		return err
	}
	req.Header.Set(MachineHeader, token)
	return nil
}

// SignStream sets the proof of this key family on req for the streaming route of the files of a Work (the host route to the
// Orchestrator, which verifies the host and calls Core with its own assertion): the claims are those of [keySigner.Sign], with
// the digest of the body the caller declares (a nil or empty one declares the empty body) instead of a digest of buffered
// bytes. It signs no other route.
func (s *keySigner) SignStream(req *http.Request, route string, bodySHA256 []byte) error {
	if route != workfilesv1.RouteClass {
		return ErrInvalidAssertion
	}
	digest := bodyDigest(nil)
	if len(bodySHA256) > 0 {
		if len(bodySHA256) != sha256.Size {
			return ErrInvalidAssertion
		}
		digest = base64.RawURLEncoding.EncodeToString(bodySHA256)
	}
	now := time.Now()
	payload, err := json.Marshal(keyClaims{ServiceClaims{Version: 1, Issuer: HostIssuer(s.hostID), Audience: AudienceOrchestrator, Route: route, Method: req.Method, Path: requestTarget(req), BodySHA256: digest, IssuedAt: now.Unix(), ExpiresAt: now.Add(machineTTL).Unix()}, s.generation})
	if err != nil {
		return err
	}
	sig := ed25519.Sign(s.key, append([]byte(s.domain), payload...))
	req.Header.Set(s.header, base64.RawURLEncoding.EncodeToString(payload)+"."+base64.RawURLEncoding.EncodeToString(sig))
	return nil
}

// DeclaredBodySHA256 returns the 32 raw bytes of the sha256 the assertion declares for the body, or false when the claim is not
// one. A call without a body declares the digest of the empty body, which is a sha256 as well.
func (c ServiceClaims) DeclaredBodySHA256() ([]byte, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(c.BodySHA256)
	if err != nil || len(raw) != sha256.Size {
		return nil, false
	}
	return raw, true
}

// VerifyStreamHTTP serves next only for a valid machine assertion of route from one of issuers (any configured peer when empty),
// checked from the headers: the body is not read, buffered or limited here, and the handler must consume it with a bound of its
// own and compare its hash with the digest the assertion declared, which [machinehttp.DeclaredBodyDigest] returns from the
// request context. A request that carries no body (GET, HEAD, DELETE) must declare the empty body. Like [MachineVerifier.VerifyHTTP]
// it strips the assertion, cookies and authorization headers from the handler request; a failure is 401 without detail.
func (v *MachineVerifier) VerifyStreamHTTP(route string, next http.Handler, issuers ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, err := v.verifyEnvelope(r.Header.Get(MachineHeader), route, r.Method, requestTarget(r), issuers)
		declared, ok := claims.DeclaredBodySHA256()
		if err == nil && (!ok || (!hasBody(r.Method) && !hmac.Equal([]byte(claims.BodySHA256), []byte(bodyDigest(nil))))) {
			err = ErrInvalidAssertion
		}
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"v":1,"code":"unauthenticated"}`))
			return
		}
		ctx := context.WithValue(r.Context(), machineKey{}, claims)
		clone := r.Clone(machinehttp.WithDeclaredBodyDigest(ctx, declared))
		for _, h := range []string{MachineHeader, Header, ActorKeyHeader, "Cookie", "Authorization"} {
			clone.Header.Del(h)
		}
		next.ServeHTTP(w, clone)
	})
}

// hasBody reports whether a request of method may carry a body the assertion declares a digest for.
func hasBody(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodDelete, http.MethodOptions:
		return false
	}
	return true
}
