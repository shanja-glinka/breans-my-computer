package serviceauth

import (
	"crypto/ed25519"
	"net/http"
)

// PersonalMachineHeader carries the asymmetric machine proof for enrolled owner workers.
const PersonalMachineHeader = "X-Breans-Personal-Machine"

// personalMachineDomain prefixes every signed personal machine projection.
const personalMachineDomain = "breans-personal-machine-v1:"

// PersonalPeer is current public machine authority. Revoked records remain for late receipts.
type PersonalPeer = KeyPeer

// PersonalPeerReader returns found=false only for non-personal hosts; lookup failure must fail closed.
type PersonalPeerReader = KeyPeerReader

// PersonalSigner signs the existing outbound pull protocol with one enrolled machine key.
// It never gives a host the shared operator key or a provider credential.
type PersonalSigner struct {
	keySigner
}

// NewPersonalSigner accepts only a proved positive generation and a complete Ed25519 key.
func NewPersonalSigner(key ed25519.PrivateKey, hostID string, generation int64) (*PersonalSigner, error) {
	s, err := newKeySigner(key, hostID, generation, PersonalMachineHeader, personalMachineDomain)
	if err != nil {
		return nil, err
	}
	return &PersonalSigner{keySigner: s}, nil
}

// PersonalVerifier checks dynamic owner credentials and delegates unrelated legacy peers.
// Personal records cannot authenticate through a configured shared HMAC key of the same name.
type PersonalVerifier struct {
	keyVerifier
}

// NewPersonalVerifier composes the dynamic personal registry with optional static host peers.
func NewPersonalVerifier(peers PersonalPeerReader, fallback interface {
	VerifyHTTP(string, http.Handler, ...string) http.Handler
},
) *PersonalVerifier {
	return &PersonalVerifier{keyVerifier{header: PersonalMachineHeader, domain: personalMachineDomain, peers: peers, fallback: fallback}}
}
