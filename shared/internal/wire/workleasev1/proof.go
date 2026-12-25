package workleasev1

import (
	"crypto/ed25519"
	"encoding/base64"
	"strings"
	"time"
)

// Proof kinds separate the three Core-signed claims, so a signature over one never verifies another.
const (
	ProofRoute     = "route"
	ProofLease     = "lease"
	ProofFreshness = "freshness"
)

const (
	proofPrefix = "ed25519.v1."
	proofDomain = "breans.work-lease.v1"
)

// FreshnessClaim binds a signed start window to its exact committed sync (IMPL-083 phase 4 §4.1).
type FreshnessClaim struct {
	OperationID string     `json:"operationId"`
	Host        HostScope  `json:"host"`
	Target      SyncTarget `json:"target"`
	LeaseID     string     `json:"leaseId"`
	IssuedAt    time.Time  `json:"issuedAt"`
	NotAfter    time.Time  `json:"notAfter"`
}

// RouteClaim is the signed content of a route grant: the grant without its own proof.
func (g RouteGrant) RouteClaim() RouteGrant {
	g.Proof = ""
	return g
}

// LeaseClaim is the signed content of a lease: the lease without its own proof. The grant inside keeps its proof.
func (l Lease) LeaseClaim() Lease {
	l.Proof = ""
	return l
}

// ProofMessage is the exact byte string Core signs for one claim kind.
func ProofMessage(kind string, claim any) ([]byte, error) {
	digest, err := DigestOf(claim)
	if err != nil {
		return nil, err
	}
	return []byte(proofDomain + "\x00" + kind + "\x00" + digest), nil
}

// SignProof signs a claim with Core's Ed25519 key.
func SignProof(key ed25519.PrivateKey, kind string, claim any) (string, error) {
	msg, err := ProofMessage(kind, claim)
	if err != nil {
		return "", err
	}
	return proofPrefix + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, msg)), nil
}

// VerifyProof reports whether proof is Core's signature over claim of this kind. A malformed proof, a foreign key or a
// different claim never verifies.
func VerifyProof(key ed25519.PublicKey, kind string, claim any, proof string) bool {
	if len(key) != ed25519.PublicKeySize || len(proof) > MaxProofBytes {
		return false
	}
	raw, ok := strings.CutPrefix(proof, proofPrefix)
	if !ok {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	msg, err := ProofMessage(kind, claim)
	return err == nil && ed25519.Verify(key, msg, sig)
}

// VerifyLease checks both Core signatures of an issued lease: its route grant and the frozen lease itself.
func VerifyLease(key ed25519.PublicKey, l Lease) bool {
	return l.valid() &&
		VerifyProof(key, ProofRoute, l.Grant.RouteClaim(), l.Grant.Proof) &&
		VerifyProof(key, ProofLease, l.LeaseClaim(), l.Proof)
}
