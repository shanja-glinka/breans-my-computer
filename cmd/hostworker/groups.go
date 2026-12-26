package main

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// reapGrace is how long a model CLI group of an earlier worker gets to end after TERM before KILL (IMPL-059 B15b).
const reapGrace = 2 * time.Second

// earlierTurnEnded refuses proof while a group that could belong to the turn is still unresolved.
func earlierTurnEnded(left processhost.ReapResult) func(turn string) error {
	return func(turn string) error {
		if left.Blocks(turn) {
			return fmt.Errorf("process groups %v of an earlier worker cannot be read", left.Undecided)
		}
		return nil
	}
}

// retryEarlierTurns revisits the startup snapshot only. The recovered journal excludes current turns and JobProofs protects saved results.
func retryEarlierTurns(ctx context.Context, groups *processhost.Registry, left processhost.ReapResult, proof *hostworker.TurnProof, interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if len(left.Undecided) > 0 {
			next, err := groups.Retry(ctx, reapGrace, left)
			if err != nil {
				proof.Log.WarnContext(ctx, "cannot reap earlier model processes", slog.Any("error", err))
			}
			left = next
			proof.Stop = earlierTurnEnded(left)
		}
		if err := proof.Prove(ctx); err != nil || len(left.Undecided) != 0 {
			continue
		}
		if turns, err := proof.Journal.ProvableTurns(ctx); err == nil && len(turns) == 0 {
			return
		}
	}
}

// personalGroups is the record of the model CLI process groups of a personal computer, under its state directory. It is
// nil on every other host: their runs keep the launcher's proof (IMPL-059 B7) and records nothing here.
func personalGroups(cfg config.HostWorkerConfig, state string) (*processhost.Registry, error) {
	if cfg.PersonalKeyRoot == "" {
		return nil, nil
	}
	return processhost.NewRegistry(filepath.Join(state, "children"))
}
