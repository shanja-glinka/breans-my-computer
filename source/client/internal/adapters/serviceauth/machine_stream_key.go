package serviceauth

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"net/http"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
)

// streamFallback is a fallback verifier that also verifies streaming calls from the headers alone; [MachineVerifier] and the
// verifiers of the key families are.
type streamFallback interface {
	VerifyStreamHTTP(route string, next http.Handler, issuers ...string) http.Handler
}

// VerifyStreamHTTP is [keyVerifier.VerifyHTTP] for the streaming host call of the files of a Work: the proof is verified from
// the headers alone, the body is neither read nor buffered, and the digest the proof declares for it reaches the handler through
// [machinehttp.DeclaredBodyDigest], which the handler compares with the bytes it consumes. A request without this family's
// header goes to the fallback chain under the same rules as for [keyVerifier.VerifyHTTP]. Only the route of the files is
// streamed, and only by a machine whose key is active: a drained machine has no route to finish here. A call that has no body
// (GET, HEAD, DELETE) must declare the empty body. A failure is 401 without detail.
func (v *keyVerifier) VerifyStreamHTTP(route string, next http.Handler, issuers ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertion := r.Header.Get(v.header)
		if assertion == "" {
			delegated, err := v.delegates(r)
			fallback, ok := v.fallback.(streamFallback)
			if err != nil || !delegated || !ok {
				keyUnauthorized(w)
				return
			}
			fallback.VerifyStreamHTTP(route, next, issuers...).ServeHTTP(w, r)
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
		declared, declaredOK := claims.DeclaredBodySHA256()
		now := time.Now().Unix()
		if !declaredOK || claims.Version != 1 || claims.Audience != AudienceOrchestrator || route != workfilesv1.RouteClass || claims.Route != route ||
			claims.Method != r.Method || claims.Path != requestTarget(r) ||
			(!hasBody(r.Method) && !hmac.Equal([]byte(claims.BodySHA256), []byte(bodyDigest(nil)))) ||
			claims.ExpiresAt < now || claims.IssuedAt > now+5 || claims.ExpiresAt-claims.IssuedAt > int64(machineTTL/time.Second) ||
			claims.Generation != peer.Generation || peer.State != "active" || (len(issuers) > 0 && !slices.Contains(issuers, claims.Issuer)) {
			keyUnauthorized(w)
			return
		}
		ctx := context.WithValue(context.WithValue(r.Context(), machineKey{}, claims.ServiceClaims), keyFamilyKey{}, v.header)
		clone := r.Clone(machinehttp.WithDeclaredBodyDigest(ctx, declared))
		for _, header := range []string{v.header, MachineHeader, Header, ActorKeyHeader, "Cookie", "Authorization", PersonalMachineHeader, SharedMachineHeader} {
			clone.Header.Del(header)
		}
		next.ServeHTTP(w, clone)
	})
}
