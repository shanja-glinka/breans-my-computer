package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worklocalbroker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// localLaneSecretFD is the descriptor number of the secret in the work core: the first of exec.Cmd.ExtraFiles.
const localLaneSecretFD = 3

// localLane is the protected local Work lane of this computer (IMPL-083 phase 4 §4.2): the broker socket served to the
// supervised work core, its secret handed over an inherited pipe, and the runtime that keeps the leases fresh. The
// socket answers "unavailable" until the runtime is built after the worker's registration.
type localLane struct {
	socketPath string
	secret     []byte
	runtime    atomic.Pointer[hostworker.LocalWorkRuntime]
	// finals keeps the final action each local attempt committed; the relay of the assistant tools records it and the runtime's turns read it.
	finals *hostworker.LocalFinals
	// relay passes the work core's representative relay to the Orchestrator through the host link (IMPL-083 phase 4 L6); nil until main
	// wires the link, and then every relay is unavailable.
	relay func(context.Context, workconvv1.AssistantRelayRequest) (workconvv1.AssistantRelayResponse, error)
}

// newLocalLane opens the socket when HOST_WORK_LEASE_PUBLIC_KEY is set; without it there is no lane and nil is returned.
func newLocalLane(cfg config.HostWorkerConfig, state string) (*localLane, func(context.Context) error, error) {
	if cfg.WorkLeasePublicKey == "" {
		return nil, nil, nil
	}
	if _, err := config.WorkLeasePublicKey(cfg.WorkLeasePublicKey); err != nil {
		return nil, nil, err
	}
	secret, err := worklocalbroker.NewSecret()
	if err != nil {
		return nil, nil, err
	}
	ln, path, err := worklocalbroker.Listen(filepath.Join(state, "wl"))
	if err != nil {
		return nil, nil, err
	}
	lane := &localLane{socketPath: path, secret: secret, finals: hostworker.NewLocalFinals()}
	server, err := worklocalbroker.NewServer(laneLedger{lane: lane}, secret, uint32(os.Getuid())) //nolint:gosec // a uid is never negative
	if err != nil {
		_ = ln.Close()
		return nil, nil, err
	}
	return lane, func(ctx context.Context) error { return server.Serve(ctx, ln) }, nil
}

// workCoreFiles hands the secret to one start of the work core: a fresh pipe whose read end is the core's fd 3, and
// the environment that names it. The value never appears in the environment or a log.
func (l *localLane) workCoreFiles() (files []*os.File, env []string, closeAll func(), err error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	if err = worklocalbroker.WriteSecret(w, l.secret); err != nil {
		_ = r.Close()
		_ = w.Close()
		return nil, nil, nil, err
	}
	if err = w.Close(); err != nil {
		_ = r.Close()
		return nil, nil, nil, err
	}
	env = []string{"WORKCORE_ASSISTANT_SOCKET=" + l.socketPath, fmt.Sprintf("WORKCORE_ASSISTANT_SECRET_FD=%d", localLaneSecretFD)}
	return []*os.File{r}, env, func() { _ = r.Close() }, nil
}

// build waits for the worker's registration, reads the scope of the provider login from the Orchestrator and builds
// the runtime. It retries with a pause until ctx ends; the socket refuses requests meanwhile.
func (l *localLane) build(ctx context.Context, cfg config.HostWorkerConfig, link *hostclient.Client, state string, generation func() int64, runner hostworker.LocalTurnRunner, logger *slog.Logger) {
	key, err := config.WorkLeasePublicKey(cfg.WorkLeasePublicKey)
	if err != nil {
		logger.WarnContext(ctx, "local work lane is off", slog.String("reason", "lease key"))
		return
	}
	executors := cfg.PersonalExecutors()
	if len(executors) != 1 {
		logger.WarnContext(ctx, "local work lane is off: it needs exactly one personal executor")
		return
	}
	journal, err := hostjournal.New(filepath.Join(state, "work-local"))
	if err != nil {
		logger.WarnContext(ctx, "local work lane is off", slog.Any("error", err))
		return
	}
	broker, err := brokerInstance(filepath.Join(state, "work-local"))
	if err != nil {
		logger.WarnContext(ctx, "local work lane is off", slog.Any("error", err))
		return
	}
	for ctx.Err() == nil {
		gen := generation()
		if gen > 0 {
			rt, err := l.buildOnce(ctx, link, journal, key, workleasev1.HostScopeRequest{
				Header: wire.V1(), HostID: cfg.HostID, BrokerInstance: broker, WorkerGeneration: gen, Provider: executors[0],
			}, runner, logger)
			if err == nil {
				rt.Recover(ctx)
				l.runtime.Store(rt)
				logger.InfoContext(ctx, "local work lane ready", slog.String("provider", executors[0]))
				rt.Run(ctx)
				return
			}
			logger.WarnContext(ctx, "local work lane not ready", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (l *localLane) buildOnce(ctx context.Context, link *hostclient.Client, journal *hostjournal.Journal, key ed25519.PublicKey, req workleasev1.HostScopeRequest, runner hostworker.LocalTurnRunner, logger *slog.Logger) (*hostworker.LocalWorkRuntime, error) {
	scope, err := link.WorkLeaseScope(ctx, req)
	if err != nil {
		return nil, err
	}
	if !scope.Matches(req) {
		return nil, errors.New("work lease scope answers another request")
	}
	ledger, err := hostworker.NewLocalWorkLedger(ctx, journal, scope.Host, time.Now)
	if err != nil {
		return nil, err
	}
	rt, err := hostworker.NewLocalWorkRuntime(ledger, link, key, runner, randomID, logger)
	if err != nil {
		return nil, err
	}
	return rt.WithFinals(l.finals), nil
}

// assistantActs relays the representative actions of this lane's local attempts to the work core on its socket in workCoreDir. The relay
// records the finals in the lane's record. It is nil with no lane or no work core directory, and a local turn then refuses the assistant tools.
func (l *localLane) assistantActs(workCoreDir string) (*hostworker.LocalAssistantActs, error) {
	if l == nil || workCoreDir == "" {
		return nil, nil
	}
	client := workapi.NewClient(filepath.Join(workCoreDir, workSocketName), workskillv1.MaxToolRequestTimeout)
	acts, err := hostworker.NewLocalAssistantActs(client, l.finals)
	if err != nil {
		return nil, err
	}
	return acts.WithGitHub(), nil
}

// brokerInstance returns the identity of this computer's broker, kept beside its ledger: a restart reloads the same ledger under
// the same identity, so the leases and close fences of the ledger stay its own and are reconciled from its journal (phase 4 §4.2).
func brokerInstance(dir string) (string, error) {
	path := filepath.Join(dir, "broker-instance")
	if b, err := os.ReadFile(path); err == nil { //nolint:gosec // a file of this worker's own state directory
		id := strings.TrimSpace(string(b))
		if !workleasev1.ValidIDs(id) {
			return "", errors.New("broker instance file is damaged")
		}
		return id, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	id, err := randomID()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return id, os.WriteFile(path, []byte(id+"\n"), 0o600)
}

func randomID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// authority completes a local start from the lease of the running runtime; without a lane or before the runtime exists every
// local start is refused.
func (l *localLane) authority(ctx context.Context, req workleasev1.StartRequest, env ports.Envelope, p ports.PrincipalInfo) (ports.Envelope, error) {
	if l == nil {
		return env, worklocalbroker.ErrUnavailable
	}
	rt := l.runtime.Load()
	if rt == nil {
		return env, worklocalbroker.ErrUnavailable
	}
	return rt.Authority(ctx, req, env, p)
}

// laneLedger adapts the runtime to the socket server; before the runtime exists every call is unavailable.
type laneLedger struct{ lane *localLane }

func (a laneLedger) rt() (*hostworker.LocalWorkRuntime, error) {
	rt := a.lane.runtime.Load()
	if rt == nil {
		return nil, worklocalbroker.ErrUnavailable
	}
	return rt, nil
}

func (a laneLedger) Accept(ctx context.Context, req workleasev1.StartRequest) (worklocalbroker.State, error) {
	rt, err := a.rt()
	if err != nil {
		return worklocalbroker.State{}, err
	}
	st, native, err := rt.Accept(ctx, req)
	return worklocalbroker.State{State: st, NativeTurnID: native}, laneError(err)
}

func (a laneLedger) Status(ctx context.Context, req workleasev1.StatusRequest) (worklocalbroker.State, error) {
	rt, err := a.rt()
	if err != nil {
		return worklocalbroker.State{}, err
	}
	st, native, err := rt.Status(ctx, req)
	return worklocalbroker.State{State: st, NativeTurnID: native}, laneError(err)
}

func (a laneLedger) WaitChanges(ctx context.Context, req workleasev1.WaitChangesRequest) (worklocalbroker.State, error) {
	rt, err := a.rt()
	if err != nil {
		return worklocalbroker.State{}, err
	}
	st, native, err := rt.WaitChanges(ctx, req)
	return worklocalbroker.State{State: st, NativeTurnID: native}, laneError(err)
}

func (a laneLedger) Cancel(ctx context.Context, req workleasev1.CancelRequest) (workleasev1.CancelResponse, error) {
	rt, err := a.rt()
	if err != nil {
		return workleasev1.CancelResponse{}, err
	}
	out, err := rt.Cancel(ctx, req)
	return out, laneError(err)
}

// AssistantRelay passes one relay of the work core to the link. Without a link it is unavailable, and a refusal of the link keeps its
// meaning on the lane.
func (a laneLedger) AssistantRelay(ctx context.Context, req workconvv1.AssistantRelayRequest) (workconvv1.AssistantRelayResponse, error) {
	relay := a.lane.relay
	if relay == nil {
		return workconvv1.AssistantRelayResponse{}, worklocalbroker.ErrUnavailable
	}
	resp, err := relay(ctx, req)
	if err != nil {
		return workconvv1.AssistantRelayResponse{}, relayError(err)
	}
	return resp, nil
}

func (a laneLedger) Lease(ctx context.Context, scope workleasev1.WorkScope) (workleasev1.Lease, error) {
	rt, err := a.rt()
	if err != nil {
		return workleasev1.Lease{}, err
	}
	l, err := rt.Lease(ctx, scope)
	return l, laneError(err)
}

// laneError maps the ledger's errors to the lane's codes; an unclassified failure is unavailable, so the caller repeats
// the same operation with the same key.
func laneError(err error) error {
	if err == nil {
		return nil
	}
	switch hostworker.LocalErrorKind(err) {
	case "stale":
		return worklocalbroker.ErrStale
	case "conflict":
		return worklocalbroker.ErrConflict
	case "not_found":
		return worklocalbroker.ErrNotFound
	case "capacity":
		return worklocalbroker.ErrCapacity
	}
	if errors.Is(err, workleasev1.ErrInvalid) {
		return worklocalbroker.ErrInvalid
	}
	return errors.Join(worklocalbroker.ErrUnavailable, err)
}

// relayError maps a link error of the relay to the lane's code. A wire refusal keeps its meaning (forbidden, idempotency conflict,
// invalid request); any other failure is unavailable.
func relayError(err error) error {
	switch wire.CodeOf(err) {
	case wire.CodeForbidden:
		return worklocalbroker.ErrForbidden
	case wire.CodeIdempotencyConflict:
		return worklocalbroker.ErrConflict
	case wire.CodeInvalidRequest:
		return worklocalbroker.ErrInvalid
	}
	if errors.Is(err, workleasev1.ErrInvalid) {
		return worklocalbroker.ErrInvalid
	}
	return errors.Join(worklocalbroker.ErrUnavailable, err)
}
