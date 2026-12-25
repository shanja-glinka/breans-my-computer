package hostworker

import (
	"context"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// ownKeyRoute reports an envelope whose selected route names a user's own
// provider key (IMPL-050 D-B). Such a turn never acquires the principal's
// sealed CLI login: the platform subscription is not used for it.
func ownKeyRoute(env ports.Envelope) bool {
	if env.SelectedRoute == nil {
		return false
	}
	return wire.RouteKindOf(env.SelectedRoute.ConnectionID) == wire.RouteOwnKey
}

// revealOwnKey asks the Orchestrator for the attempt's own key after the
// dispatching ack, when Core has re-checked the permit. It returns the
// secret or a no_send code; the secret is only placed into the turn.
func (w *Worker) revealOwnKey(ctx context.Context, env ports.Envelope) (secret, code string) {
	if w.cfg.ProviderKeys == nil {
		return "", "own_key_unsupported"
	}
	key, err := w.cfg.ProviderKeys.ProviderKey(ctx, env.AttemptID, env.Fence)
	provider, known := wire.KeyProviderForExecutor(env.Executor)
	if err != nil || key.Secret == "" || !known || key.Provider != provider {
		return "", "own_key_unavailable"
	}
	return key.Secret, ""
}
