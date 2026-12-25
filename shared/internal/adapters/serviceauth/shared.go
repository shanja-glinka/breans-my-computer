package serviceauth

import (
	"crypto/ed25519"
	"net/http"
)

// SharedMachineHeader carries the asymmetric machine proof of shared host
// workers, which an administrator connects from the panel (D-92). It is a
// separate family from [PersonalMachineHeader]: its proof never verifies as a
// personal one and the reverse holds too.
const SharedMachineHeader = "X-Breans-Shared-Machine"

// sharedMachineDomain prefixes every signed shared machine projection.
const sharedMachineDomain = "breans-shared-machine-v1:"

// SharedSigner signs the outbound pull protocol with one shared worker's enrolled machine key.
type SharedSigner struct {
	keySigner
}

// NewSharedSigner accepts only a proved positive generation and a complete Ed25519 key.
func NewSharedSigner(key ed25519.PrivateKey, hostID string, generation int64) (*SharedSigner, error) {
	s, err := newKeySigner(key, hostID, generation, SharedMachineHeader, sharedMachineDomain)
	if err != nil {
		return nil, err
	}
	return &SharedSigner{keySigner: s}, nil
}

// SharedVerifier verifies a shared host only by its enrolled key and generation,
// never by an HMAC key. A request without the shared header goes to fallback
// unless its HMAC assertion names a shared host; a request with the shared header
// from an unknown host, or with a bad proof, is refused.
type SharedVerifier struct {
	keyVerifier
}

// NewSharedVerifier composes the shared worker registry with the fallback chain of
// the other host families. A shared host presenting an HMAC or personal proof is refused,
// because only the shared header proves a shared host.
func NewSharedVerifier(peers KeyPeerReader, fallback interface {
	VerifyHTTP(string, http.Handler, ...string) http.Handler
},
) *SharedVerifier {
	return &SharedVerifier{keyVerifier{header: SharedMachineHeader, domain: sharedMachineDomain, peers: peers, fallback: fallback}}
}
