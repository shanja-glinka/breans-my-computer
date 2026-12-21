package serviceauth

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/transferv1"
)

// transferProof is the signed projection of an archive request: the machine claims of the route, the
// transfer fields, and for the shared family the generation of the key that signed it.
type transferProof struct {
	ServiceClaims
	transferv1.Claims
	Generation int64 `json:"generation,omitempty"`
}

// TransferVerifier checks the proof of an archive request before any byte of its body is read. It accepts
// the main HMAC family of host keys and the shared Ed25519 family of the current generation, and refuses
// everything else, including a personal machine. A shared host never proves itself with HMAC.
type TransferVerifier struct {
	hmac   *MachineVerifier
	shared KeyPeerReader
	now    func() time.Time
}

// NewTransferVerifier composes the host HMAC peers (nil when no main host has a key) with the shared
// registry (nil when shared hosts are not enabled). At least one family must be configured.
func NewTransferVerifier(hostPeers *MachineVerifier, shared KeyPeerReader) (*TransferVerifier, error) {
	if hostPeers == nil && shared == nil {
		return nil, ErrInvalidAssertion
	}
	return &TransferVerifier{hmac: hostPeers, shared: shared, now: time.Now}, nil
}

// Verify checks the proof of the archive request r of item itemID of transfer transferID. It reads the
// headers and never the body, so an unauthenticated stream is refused before any of it is buffered. The
// shared header decides the family when present; otherwise the HMAC header does. The returned proof names the
// host and the transfer claims; the archive itself is checked against those claims while it streams. Any
// failure is [ErrInvalidAssertion].
func (v *TransferVerifier) Verify(ctx context.Context, r *http.Request, transferID, itemID string) (transferv1.Proof, error) {
	if assertion := r.Header.Get(SharedMachineHeader); assertion != "" {
		return v.verifyShared(ctx, r, assertion, transferID, itemID)
	}
	return v.verifyHMAC(ctx, r, r.Header.Get(MachineHeader), transferID, itemID)
}

func (v *TransferVerifier) verifyHMAC(ctx context.Context, r *http.Request, assertion, transferID, itemID string) (transferv1.Proof, error) {
	if v.hmac == nil {
		return transferv1.Proof{}, ErrInvalidAssertion
	}
	proof, payload, provided, err := decodeTransferProof(assertion)
	if err != nil {
		return transferv1.Proof{}, err
	}
	key, known := v.hmac.keys[proof.Issuer]
	if !known || !hmac.Equal(provided, mac(key, payload)) || proof.Generation != 0 {
		return transferv1.Proof{}, ErrInvalidAssertion
	}
	if err := v.checkProof(r, proof, transferID, itemID); err != nil {
		return transferv1.Proof{}, err
	}
	host := HostID(proof.Issuer)
	// A shared host proves itself only with its enrolled key; an HMAC proof that names one is refused.
	if v.shared != nil {
		_, found, err := v.shared(ctx, host)
		if err != nil || found {
			return transferv1.Proof{}, ErrInvalidAssertion
		}
	}
	return transferv1.Proof{Host: host, Claims: proof.Claims}, nil
}

func (v *TransferVerifier) verifyShared(ctx context.Context, r *http.Request, assertion, transferID, itemID string) (transferv1.Proof, error) {
	if v.shared == nil {
		return transferv1.Proof{}, ErrInvalidAssertion
	}
	proof, payload, sig, err := decodeTransferProof(assertion)
	if err != nil {
		return transferv1.Proof{}, err
	}
	host := HostID(proof.Issuer)
	if host == "" {
		return transferv1.Proof{}, ErrInvalidAssertion
	}
	peer, found, err := v.shared(ctx, host)
	if err != nil || !found || len(peer.PublicKey) != ed25519.PublicKeySize ||
		!ed25519.Verify(peer.PublicKey, append([]byte(sharedMachineDomain), payload...), sig) {
		return transferv1.Proof{}, ErrInvalidAssertion
	}
	// Only the current generation of an active key may move an archive; a drained key cannot.
	if peer.State != "active" || peer.Generation < 1 || proof.Generation != peer.Generation {
		return transferv1.Proof{}, ErrInvalidAssertion
	}
	if err := v.checkProof(r, proof, transferID, itemID); err != nil {
		return transferv1.Proof{}, err
	}
	return transferv1.Proof{Host: host, Shared: true, Claims: proof.Claims}, nil
}

// checkProof checks the claims that do not depend on the family: version, audience, route class, method,
// the exact path of the item, the lifetime, the transfer and item the path names, the command and fence,
// and the archive digest that binds the body.
func (v *TransferVerifier) checkProof(r *http.Request, proof transferProof, transferID, itemID string) error {
	now := v.now().Unix()
	digest, err := requestDigest(r.Method, proof.Claims)
	if err != nil {
		return ErrInvalidAssertion
	}
	expectedPath, err := archivePath(r.Method, transferID, itemID)
	if err != nil {
		return ErrInvalidAssertion
	}
	if proof.Version != 1 || proof.Audience != AudienceOrchestrator || proof.Route != transferv1.RouteClass ||
		proof.Method != r.Method || proof.Path != requestTarget(r) || requestTarget(r) != expectedPath ||
		!hmac.Equal([]byte(proof.BodySHA256), []byte(digest)) ||
		proof.ExpiresAt < now || proof.IssuedAt > now+5 || proof.ExpiresAt-proof.IssuedAt > int64(machineTTL/time.Second) ||
		HostID(proof.Issuer) == "" ||
		proof.TransferID != transferID || proof.ItemID != itemID || !transferv1.ValidItemID(itemID) ||
		uuid.Validate(proof.CommandID) != nil || proof.Fence < 1 || proof.Size < 1 || !transferv1.ValidDigest(proof.SHA256) {
		return ErrInvalidAssertion
	}
	return nil
}

// SignTransfer sets the HMAC proof of the archive request req for claims. The issuer of the signer must be
// a host issuer; the method of req decides the path and the digest that binds the body.
func (s *MachineSigner) SignTransfer(req *http.Request, claims transferv1.Claims) error {
	digest, err := requestDigest(req.Method, claims)
	if err != nil {
		return err
	}
	now := s.now()
	payload, err := json.Marshal(transferProof{
		ServiceClaims{
			Version: 1, Issuer: s.issuer, Audience: s.audience, Route: transferv1.RouteClass,
			Method: req.Method, Path: requestTarget(req), BodySHA256: digest,
			IssuedAt: now.Unix(), ExpiresAt: now.Add(machineTTL).Unix(),
		},
		claims, 0,
	})
	if err != nil {
		return err
	}
	req.Header.Set(MachineHeader, base64.RawURLEncoding.EncodeToString(payload)+"."+base64.RawURLEncoding.EncodeToString(mac(s.key, payload)))
	return nil
}

// SignTransfer sets the shared Ed25519 proof of the archive request req for claims, with the generation
// of the signer's key. It is the proof a connected shared worker sends.
func (s *SharedSigner) SignTransfer(req *http.Request, claims transferv1.Claims) error {
	digest, err := requestDigest(req.Method, claims)
	if err != nil {
		return err
	}
	now := time.Now()
	payload, err := json.Marshal(transferProof{
		ServiceClaims{
			Version: 1, Issuer: HostIssuer(s.hostID), Audience: AudienceOrchestrator, Route: transferv1.RouteClass,
			Method: req.Method, Path: requestTarget(req), BodySHA256: digest,
			IssuedAt: now.Unix(), ExpiresAt: now.Add(machineTTL).Unix(),
		},
		claims, s.generation,
	})
	if err != nil {
		return err
	}
	sig := ed25519.Sign(s.key, append([]byte(s.domain), payload...))
	req.Header.Set(s.header, base64.RawURLEncoding.EncodeToString(payload)+"."+base64.RawURLEncoding.EncodeToString(sig))
	return nil
}

// decodeTransferProof splits and parses an assertion of either family. It returns the claims, the signed
// payload and the signature bytes, and never reads a body.
func decodeTransferProof(assertion string) (proof transferProof, payload, provided []byte, err error) {
	encoded, sig, ok := strings.Cut(assertion, ".")
	if !ok {
		return transferProof{}, nil, nil, ErrInvalidAssertion
	}
	payload, err = base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(payload) > 2048 {
		return transferProof{}, nil, nil, ErrInvalidAssertion
	}
	provided, err = base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return transferProof{}, nil, nil, ErrInvalidAssertion
	}
	if json.Unmarshal(payload, &proof) != nil {
		return transferProof{}, nil, nil, ErrInvalidAssertion
	}
	return proof, payload, provided, nil
}

// archivePath is the path a request of method names for one item, or an error for other methods.
func archivePath(method, transferID, itemID string) (string, error) {
	switch method {
	case http.MethodPost:
		return transferv1.UploadPath(transferID, itemID), nil
	case http.MethodGet:
		return transferv1.DownloadPath(transferID, itemID), nil
	}
	return "", ErrInvalidAssertion
}

// requestDigest is the value of the body digest claim of an archive request. An upload binds the digest of
// the archive it declares, which the stream must reproduce; a download has no body, so it binds the digest
// of the empty body.
func requestDigest(method string, claims transferv1.Claims) (string, error) {
	switch method {
	case http.MethodPost:
		raw, err := hex.DecodeString(claims.SHA256)
		if err != nil || !transferv1.ValidDigest(claims.SHA256) {
			return "", ErrInvalidAssertion
		}
		return base64.RawURLEncoding.EncodeToString(raw), nil
	case http.MethodGet:
		return bodyDigest(nil), nil
	}
	return "", ErrInvalidAssertion
}
