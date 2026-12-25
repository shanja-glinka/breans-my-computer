package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/orchclient"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/sharedv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"
)

// readSharedTicket reads the create response of the administrator's panel: the
// host identifier and the one-time token of a shared worker.
func readSharedTicket(path string) (sharedv1.CreateResponse, error) {
	raw, err := readBounded(path)
	if err != nil {
		return sharedv1.CreateResponse{}, err
	}
	var ticket sharedv1.CreateResponse
	if json.Unmarshal(raw, &ticket) != nil || wire.CheckVersion(ticket.V) != nil || ticket.ID == "" || ticket.HostID == "" || ticket.Token == "" {
		return ticket, errors.New("invalid shared worker enrollment")
	}
	return ticket, nil
}

// enrollShared proves the sealed key of this machine against its one-time
// enrollment token. The HOST_ID must name the shared worker of the ticket, and
// the ticket must not have expired.
func enrollShared(ctx context.Context, cfg config.HostPairConfig, identity personalkey.Identity, key ed25519.PrivateKey, ticketPath string) error {
	ticket, err := readSharedTicket(ticketPath)
	if err != nil {
		return err
	}
	if ticket.HostID != identity.HostID || !ticket.ExpiresAt.After(clock.NewSystem().Now()) {
		return errors.New("enrollment token is expired or belongs to another worker")
	}
	in, err := proveSharedWorker(ticket, identity.PublicKey, key)
	if err != nil {
		return err
	}
	if cfg.OrchURL == "" {
		return errors.New("HOST_ORCH_URL is required")
	}
	// Enrollment only: the client never reads worker availability, so this CLI,
	// which has no process logger, passes none.
	client := orchclient.New(machinehttp.NewClient(cfg.OrchURL, 10*time.Second, enrollmentSigner{}), orchclient.Config{})
	worker, err := client.EnrollSharedWorker(ctx, in)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(worker)
}

// proveSharedWorker builds the one-use enrollment proof for a created worker.
// It signs the exact bytes that Orchestrator verifies, and neither the private
// key nor its seed leaves the caller. The key must match the public key.
func proveSharedWorker(created sharedv1.CreateResponse, public ed25519.PublicKey, key ed25519.PrivateKey) (sharedv1.EnrollRequest, error) {
	if len(key) != ed25519.PrivateKeySize || len(public) != ed25519.PublicKeySize || !public.Equal(key.Public()) {
		return sharedv1.EnrollRequest{}, wire.NewError(wire.CodeInvalidRequest, "invalid machine proof")
	}
	e := orch.SharedEnrollment{ChallengeID: created.ID, Token: created.Token, HostID: created.HostID, PublicKey: public}
	e.Signature = ed25519.Sign(key, e.SigningBytes())
	return sharedv1.EnrollRequest{Header: wire.V1(), ChallengeID: e.ChallengeID, Token: e.Token, HostID: e.HostID, PublicKey: e.PublicKey, Signature: e.Signature}, nil
}
