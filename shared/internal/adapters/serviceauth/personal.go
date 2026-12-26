package serviceauth

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"sync"
	"time"
)

// PersonalMachineHeader carries the asymmetric machine proof for enrolled owner workers.
const PersonalMachineHeader = "X-Breans-Personal-Machine"

// personalMachineDomain prefixes every signed personal machine projection.
const personalMachineDomain = "breans-personal-machine-v2:"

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
	return NewPersonalProcess(hostID, generation, func() (ed25519.PrivateKey, error) {
		return append(ed25519.PrivateKey(nil), s.key...), nil
	})
}

// NewPersonalProcess renews short process credentials from the host vault. Load
// must return a fresh private buffer, which is erased immediately after signing.
func NewPersonalProcess(hostID string, generation int64, load func() (ed25519.PrivateKey, error)) (*PersonalSigner, error) {
	if hostID == "" || generation < 1 || load == nil {
		return nil, ErrInvalidAssertion
	}
	return &PersonalSigner{keySigner{hostID: hostID, generation: generation, header: PersonalMachineHeader, domain: personalMachineDomain, process: &shortProcess{load: load}}}, nil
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
	// Embedded, single-instance verifiers keep a bounded replay window.
	var mu sync.Mutex
	seen := map[string]time.Time{}
	claim := func(_ context.Context, _ string, _ []byte, _ int64, _ string, nonce []byte) bool {
		mu.Lock()
		defer mu.Unlock()
		now := time.Now()
		for id, until := range seen {
			if now.After(until) {
				delete(seen, id)
			}
		}
		if _, ok := seen[string(nonce)]; ok || len(seen) >= 65536 {
			return false
		}
		seen[string(nonce)] = now.Add(2 * machineTTL)
		return true
	}
	return &PersonalVerifier{keyVerifier{claim: claim, header: PersonalMachineHeader, domain: personalMachineDomain, peers: peers, fallback: fallback}}
}

// WithProofStore selects the durable, replica-wide nonce claim before serving requests.
func (v *PersonalVerifier) WithProofStore(claim func(context.Context, string, []byte, int64, string, []byte) bool) *PersonalVerifier {
	v.claim = claim
	return v
}
