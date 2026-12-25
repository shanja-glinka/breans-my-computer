package personalclient

import (
	"context"
	"crypto/ed25519"
	"encoding/json"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

// Transport is the bounded outgoing machine channel; Core uses its pair signer.
type Transport interface {
	Post(context.Context, string, string, any, any) error
}

// Client issues typed personal-worker calls over the existing outbound channel.
type Client struct{ http Transport }

// New uses a caller-owned bounded transport; it does not manage credentials or listeners.
func New(transport Transport) *Client { return &Client{http: transport} }

// Prove builds the exact one-use enrollment signature; neither the private key nor its seed is sent. It carries no answer to
// «use my sign-in in Claude/Codex», which is no consent (D-165 item 1, review r4-computer U01); a consent is given only through
// [ProveAnswer].
func Prove(challenge personalv1.ChallengeResponse, public []byte, key ed25519.PrivateKey) (personalv1.EnrollRequest, error) {
	return ProveAnswer(challenge, public, key, false)
}

// ProveAnswer builds the enrollment signature with the owner's answer to «use my sign-in in Claude/Codex» (D-165 item 1): the
// answer is signed with the rest, so the Orchestrator stores exactly what the machine's program was told.
func ProveAnswer(challenge personalv1.ChallengeResponse, public []byte, key ed25519.PrivateKey, ownLogin bool) (personalv1.EnrollRequest, error) {
	if len(key) != ed25519.PrivateKeySize || len(public) != ed25519.PublicKeySize || !ed25519.PublicKey(public).Equal(key.Public()) {
		return personalv1.EnrollRequest{}, wire.NewError(wire.CodeInvalidRequest, "invalid machine proof")
	}
	in := personalv1.EnrollRequest{Header: wire.V1(), ChallengeID: challenge.ID, Token: challenge.Token, OwnerID: challenge.OwnerID, HostID: challenge.HostID, PublicKey: public, OwnLoginConsent: ownLogin}
	// The signing projection deliberately excludes the transport header and signature; it is the field order of
	// orchestration.PersonalEnrollment.SigningBytes.
	projection := struct {
		ChallengeID     string `json:"challengeId"`
		Token           string `json:"token"`
		OwnerID         string `json:"ownerId"`
		HostID          string `json:"hostId"`
		PublicKey       []byte `json:"publicKey"`
		Signature       []byte `json:"signature"`
		OwnLoginConsent bool   `json:"ownLoginConsent,omitempty"`
	}{in.ChallengeID, in.Token, in.OwnerID, in.HostID, in.PublicKey, nil, in.OwnLoginConsent}
	raw, err := json.Marshal(projection)
	if err != nil {
		return personalv1.EnrollRequest{}, err
	}
	in.Signature = ed25519.Sign(key, append([]byte("breans-personal-enrollment-v1:"), raw...))
	return in, nil
}

// Enroll transmits key possession to the bounded enrollment route, never a public exec endpoint.
func (c *Client) Enroll(ctx context.Context, in personalv1.EnrollRequest) (personalv1.Worker, error) {
	in.Header = wire.V1()
	var out personalv1.Worker
	err := c.http.Post(ctx, personalv1.EnrollPath, personalv1.RouteClass, in, &out)
	return out, err
}
