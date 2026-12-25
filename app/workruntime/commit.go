package workruntime

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// prepared is one command ready for the store: the fingerprint of its payload, the item it
// names for a stale-revision refusal, and the transition that applies it.
type prepared struct {
	fingerprint string
	itemID      string
	transition  workstate.Transition
}

// bind fingerprints the payload of the operation op and returns the prepared command that
// runs transition. The payload carries the command reference the transition uses, and the
// fingerprint leaves that reference out.
func bind(op string, payload any, itemID string, transition workstate.Transition) (prepared, error) {
	fp, err := fingerprint(op, payload)
	if err != nil {
		return prepared{}, err
	}
	return prepared{fingerprint: fp, itemID: itemID, transition: transition}, nil
}

// settleEnv is what Settle needs of the command it follows: its reference and origin, and the time of the clock of the host
// in milliseconds, zero when the command carries none, so no deadline is judged (K122).
type settleEnv struct {
	directRepresentativeItemID string
	ref                        string
	origin                     threadcore.Origin
	nowMs                      int64
	AcceptanceCoverage         work.AcceptancePageCoverage
}

// settled wraps the transition of a command of the host so that work.State.Settle runs once, at its end, on the state it
// returns, with the state before the whole command as its prev (K122): the signals, the coordination item, the inbox of
// the author of a part and the progress of the cooperator follow every transition of a work from this one point, inside the
// same transaction. A work whose Core did not announce the cooperation protocol has no signals, so Settle leaves its state
// and its events as the transition made them. The transition that settles itself (work.State.Tick) is not wrapped.
func settled(env settleEnv, transition workstate.Transition) workstate.Transition {
	return func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		next, evs, outs, err := transition(s)
		if err != nil {
			return next, evs, outs, err
		}
		// The state Settle returns is kept whatever the number of events it adds: it moves the progress of the cooperator
		// (an idle turn, the end of a pause) without an event of its own, and that change is part of the command (K123). A
		// state is persisted whether or not the command has events; Settle returns next itself when nothing follows.
		after, more := next.Settle(s, evs, work.SettleInput{CommandRef: env.ref, Origin: env.origin, NowMs: env.nowMs, AcceptanceCoverage: env.AcceptanceCoverage, DirectRepresentativeItemID: env.directRepresentativeItemID})
		// An exchange of another work whose record the cooperator was shown becomes shown, and the work that sent it gets a receipt (IMPL-072 A8 step
		// 4); like Settle it reads only the state, so it follows every command.
		after, shown, receipts := after.ShowExchanges(env.ref, env.origin)
		more = append(more, shown...)
		if len(receipts) > 0 {
			outs = append(slices.Clone(outs), receipts...)
		}
		if len(more) == 0 {
			return after, evs, outs, nil
		}
		return after, append(slices.Clone(evs), more...), outs, nil
	}
}

// settle returns p with its transition wrapped by settled.
func (p prepared) settle(env settleEnv) prepared {
	p.transition = settled(env, p.transition)
	return p
}

// commit runs a prepared command through the store and turns the receipt into the result.
// A domain refusal is reported as its sentinel of package work, and a stale revision as
// work.StaleRevisionError with the item the command named, read from the returned state.
// A store may report a refusal as the receipt's refusal code, as an error that matches the
// sentinel, or as both; any other error is an infrastructure error.
func commit(ctx context.Context, store workstate.Store, workID, commandID string, p prepared) (CommandResult, error) {
	return commitVia(ctx, store.Apply, workID, commandID, p)
}

// applyFunc is the call of a store that applies one transition under a command id.
type applyFunc func(ctx context.Context, workID, commandID, fingerprint string, fn workstate.Transition) (workstate.Receipt, work.State, error)

// commitVia is commit over any call that applies a transition, such as an apply that also fixes a folder.
func commitVia(ctx context.Context, apply applyFunc, workID, commandID string, p prepared) (CommandResult, error) {
	rec, st, err := apply(ctx, workID, commandID, p.fingerprint, p.transition)
	res := CommandResult{Receipt: rec, State: st}
	if err != nil && !work.IsRefusal(err) {
		return res, fmt.Errorf("apply command %q to work %q: %w", commandID, workID, err)
	}
	if err == nil && rec.Applied {
		return res, nil
	}
	if rec.Refusal == "" {
		if err != nil {
			return res, fmt.Errorf("apply command %q to work %q: %w", commandID, workID, err)
		}
		return res, fmt.Errorf("apply command %q to work %q: store returned neither a receipt nor a refusal", commandID, workID)
	}
	return res, refusalError(rec.Refusal, st, p.itemID)
}

// refusalError maps a stored refusal code back to its domain error.
func refusalError(code string, st work.State, itemID string) error {
	sentinel := workstate.RefusalError(code)
	if sentinel == nil {
		return fmt.Errorf("store refused a command with unknown code %q", code)
	}
	if errors.Is(sentinel, work.ErrStaleRevision) {
		if item, ok := st.Item(itemID); ok {
			return work.StaleRevisionError{Current: item}
		}
	}
	return sentinel
}
