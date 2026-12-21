package personalclient

import (
	"context"
	"crypto/ed25519"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

// ProveInstallStart builds the request that starts a connection with the install token: the machine signs the token, its host
// name, its public key and what it says about itself with the private key, so the Orchestrator learns only a key the machine
// holds. The private key is not sent.
func ProveInstallStart(token, hostID, machineName, osName string, public []byte, key ed25519.PrivateKey) (personalv1.InstallStartRequest, error) {
	if len(key) != ed25519.PrivateKeySize || len(public) != ed25519.PublicKeySize || !ed25519.PublicKey(public).Equal(key.Public()) {
		return personalv1.InstallStartRequest{}, wire.NewError(wire.CodeInvalidRequest, "invalid machine proof")
	}
	signature := ed25519.Sign(key, personalv1.InstallStartSigningBytes(token, hostID, public, machineName, osName))
	return personalv1.InstallStartRequest{Header: wire.V1(), Token: token, HostID: hostID, PublicKey: public, MachineName: machineName, OS: osName, Signature: signature}, nil
}

// SignInstallPoll builds the signed question of the program about its request at now.
func SignInstallPoll(id string, now time.Time, public []byte, key ed25519.PrivateKey) (personalv1.InstallPollRequest, error) {
	if len(key) != ed25519.PrivateKeySize || len(public) != ed25519.PublicKeySize || !ed25519.PublicKey(public).Equal(key.Public()) {
		return personalv1.InstallPollRequest{}, wire.NewError(wire.CodeInvalidRequest, "invalid machine proof")
	}
	issuedAt := now.UnixMilli()
	return personalv1.InstallPollRequest{Header: wire.V1(), ID: id, IssuedAt: issuedAt, Signature: ed25519.Sign(key, personalv1.InstallPollSigningBytes(id, issuedAt))}, nil
}

// InstallStart starts a request with the install token; there is no Core assertion, the token and the key proof are the authority.
func (c *Client) InstallStart(ctx context.Context, in personalv1.InstallStartRequest) (personalv1.InstallStarted, error) {
	in.Header = wire.V1()
	var out personalv1.InstallStarted
	err := c.http.Post(ctx, personalv1.InstallStartPath, personalv1.RouteClass, in, &out)
	return out, err
}

// InstallPoll asks whether the owner confirmed the request; an approved answer carries the one-use pairing approval.
func (c *Client) InstallPoll(ctx context.Context, in personalv1.InstallPollRequest) (personalv1.InstallPollResponse, error) {
	in.Header = wire.V1()
	var out personalv1.InstallPollResponse
	err := c.http.Post(ctx, personalv1.InstallPollPath, personalv1.RouteClass, in, &out)
	return out, err
}
