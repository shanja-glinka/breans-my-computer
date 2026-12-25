package orchclient

import (
	"context"
	"log/slog"
	"time"
)

// Transport is the signed machine client; platform/machinehttp.Client
// implements it.
type Transport interface {
	Post(ctx context.Context, path, route string, in, out any) error
	Get(ctx context.Context, path, route string, out any) error
}

// Config configures the client.
type Config struct {
	// AuthorityEpoch is Core's execution_authority epoch; Orchestrator
	// refuses intake below its own (MSA-T17).
	AuthorityEpoch int64
	// QueueGrace is added to a run's timeout to form the job deadline, so a
	// job waiting for capacity expires instead of starting after Core gave up.
	QueueGrace time.Duration
	// NilOwner is used when a run carries no budget owner (quota disabled).
	NilOwner string
	// Logger is the process logger; it records an availability reason the
	// contract does not define (IMPL-059 B3). A nil logger skips that warning.
	Logger *slog.Logger
	// SignRun signs the claims of an attempt of a Work for the Orchestrator ([serviceauth.MachineSigner.SignWorkRunProof]); without it
	// such a run is refused here.
	SignRun func(claims []byte) (string, error)
}

// Client submits Core runs to the Orchestrator. It is safe for concurrent use.
type Client struct {
	http Transport
	cfg  Config
}

// New builds the client.
func New(http Transport, cfg Config) *Client {
	if cfg.QueueGrace <= 0 {
		cfg.QueueGrace = 5 * time.Minute
	}
	if cfg.NilOwner == "" {
		cfg.NilOwner = "00000000-0000-0000-0000-000000000000"
	}
	return &Client{http: http, cfg: cfg}
}
