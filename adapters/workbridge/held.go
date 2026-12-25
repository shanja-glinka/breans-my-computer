package workbridge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// maxHeldBridgeTimeout leaves time for nginx to relay the work reply before its 60-second timeout.
const maxHeldBridgeTimeout = 55 * time.Second

// WithHeldTimeout caps positive waits to the bridge budget and disables them when it cannot cover Orchestrator's reply deadline.
func WithHeldTimeout(timeout time.Duration) Option {
	return func(b *Bridge) {
		b.holdLimit = min(timeout, maxHeldBridgeTimeout)
		if timeout <= config.WorkHoldWriteTimeout {
			b.commandWaitOff.Store(true)
			b.runsWaitOff.Store(true)
		}
	}
}

// ErrWaitUnsupported is returned by [Bridge.WaitRuns] when Core refuses the held runs wait, such as an older Core or a route it does
// not know. The next call goes to Core again; the caller pauses between its probes, and its reconciliation ticks go on.
var ErrWaitUnsupported = errors.New("held runs wait is not supported by core")

// pollCommands asks for up to limit site commands with a command wait of waitMS (0 for none) and reports the stalled works. A bridge with the typed option asks
// for typed deliveries and refuses an answer that does not pass the validation of the contract.
func (b *Bridge) pollCommands(ctx context.Context, limit, waitMS int, stalled []workbridgev1.WorkStall) (workbridgev1.CommandsResponse, error) {
	body := workbridgev1.CommandsBody{Limit: limit, WaitMS: waitMS, Stalled: stalled}
	if b.typedWork {
		body.WorkContractVersion = workbridgev1.WorkCommandVersion
	}
	req := workbridgev1.HostCommandsRequest{Header: wire.V1(), CommandsBody: body}
	var resp workbridgev1.CommandsResponse
	if err := b.postWait(ctx, workbridgev1.HostCommandsPathFormat, waitMS, req, &resp); err != nil {
		return resp, err
	}
	if b.typedWork {
		if err := resp.Validate(); err != nil {
			return resp, fmt.Errorf("core answered an invalid typed command poll: %w", err)
		}
	}
	return resp, nil
}

// WithTypedWork asks the command poll of this bridge for typed Work deliveries and checks their answer. It is set only when the
// local assistant lane takes typed commands; without it the poll sends the body it always sent (IMPL-083 phase 4).
func WithTypedWork() Option {
	return func(b *Bridge) { b.typedWork = true }
}

// WaitRuns holds the request of a local core for a change of its runs (IMPL-083 phase 2, design D6): runs names each execution
// run the core knows with the token it last saw, and the answer lists the runs whose token changed, each with its current token.
// Core answers at once when a token is empty, and otherwise holds the request up to waitMS. The list holds at most
// workbridgev1.MaxRunsPerWait runs. A refusal by Core returns ErrWaitUnsupported; only a disabled wait (too short a bridge timeout)
// refuses without asking Core.
func (b *Bridge) WaitRuns(ctx context.Context, runs []workbridgev1.RunToken, waitMS int) ([]workbridgev1.RunToken, error) {
	if b.runsWaitOff.Load() {
		return nil, ErrWaitUnsupported
	}
	if len(runs) > workbridgev1.MaxRunsPerWait {
		return nil, fmt.Errorf("wait for runs: %d runs are more than %d", len(runs), workbridgev1.MaxRunsPerWait)
	}
	if waitMS < 0 || waitMS > workbridgev1.MaxWaitMS {
		return nil, fmt.Errorf("wait for runs: waitMs %d is out of bounds", waitMS)
	}
	req := workbridgev1.HostRunsWaitRequest{Header: wire.V1(), Runs: runs, WaitMS: waitMS}
	var resp workbridgev1.RunsWaitResponse
	if err := b.postWait(ctx, workbridgev1.HostRunsWaitPathFormat, waitMS, req, &resp); err != nil {
		if waitRefused(err) {
			return nil, ErrWaitUnsupported
		}
		return nil, fmt.Errorf("wait for runs: %w", err)
	}
	return resp.Runs, nil
}

func (b *Bridge) postWait(ctx context.Context, format string, waitMS int, in, out any) error {
	if waitMS > 0 && b.holdLimit > 0 {
		bounded, cancel := context.WithTimeout(ctx, b.holdLimit)
		defer cancel()
		return b.post(bounded, format, in, out)
	}
	return b.post(ctx, format, in, out)
}

// waitRefused reports whether err is Core refusing a held request because it does not know the held wait: an invalid request, an
// unknown route or a bare 404 of an older Orchestrator.
func waitRefused(err error) bool {
	if isCode(err, wire.CodeInvalidRequest) || isCode(err, wire.CodeNotFound) {
		return true
	}
	var status *machinehttp.StatusError
	return errors.As(err, &status) && status.Status == http.StatusNotFound
}
