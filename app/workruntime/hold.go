package workruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// holdOrigin is the origin of a hold: the runtime records what the executor said, as it records a report.
const holdOrigin = threadcore.OriginSystem

// holdRef is the command reference of one change of the hold of an attempt. It is derived from the execution request,
// the revision the item has when the change is made and the detail, so a retry of the same change after a lost answer
// is a receipt replay, and a later change (another detail, or the same detail after a release) is a new command.
func holdRef(executionRequestID string, revision int64, detail string) string {
	sum := sha256.Sum256([]byte(detail))
	return fmt.Sprintf("hold:%s:%d:%s", executionRequestID, revision, hex.EncodeToString(sum[:4]))
}

// workHoldRef is the command reference of one hold of the whole work. It is derived from the execution request the answer
// was for, the revision its item has when the hold is made and the moment of the limits, so a retry after a lost answer is a
// receipt replay, and a later answer (another moment, or the same one after the hold ended) is a new command.
func workHoldRef(executionRequestID string, revision, untilMs int64) string {
	return fmt.Sprintf("workhold:%s:%d:%d", executionRequestID, revision, untilMs)
}

// recordWorkHold holds the whole work until untilMs, the moment Core named for the limits of the provider (K125): no attempt
// starts before it, and Tick lifts the hold at that time. The attempt of the execution request stays open and held, so the
// reason is read from the state. A work whose Core did not announce the cooperation protocol (K117), and a host without a
// clock, hold nothing. It changes nothing when the work already holds until that moment and the item says so.
func recordWorkHold(ctx context.Context, d *Deliver, workID, executionRequestID string, untilMs int64) error {
	now := nowMs(d.clock)
	if now <= 0 {
		return nil
	}
	st, err := d.store.Load(ctx, workID)
	if err != nil {
		return fmt.Errorf("load work for a hold: %w", err)
	}
	if !st.Work.Coop {
		return nil
	}
	var item work.Item
	for _, a := range st.Attempts {
		if a.ExecutionRequestID != executionRequestID || a.Outcome != work.OutcomeOpen {
			continue
		}
		item, _ = st.Item(a.ItemID)
		break
	}
	if item.ID == "" || item.State != work.ItemRunning {
		return nil
	}
	if st.Hold != nil && st.Hold.UntilMs >= untilMs && item.WaitDetail == work.WorkHoldLimits {
		return nil
	}
	ref := workHoldRef(executionRequestID, item.Revision, untilMs)
	in := work.HoldWorkInput{CommandRef: ref, Origin: holdOrigin, ExecutionRequestID: executionRequestID, UntilMs: untilMs, NowMs: now}
	p, err := bind("HoldWork", in, item.ID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.HoldWork(in)
	})
	if err != nil {
		return err
	}
	p = p.settle(settleEnv{ref: ref, origin: holdOrigin, nowMs: now})
	if _, err := commit(ctx, d.store, workID, ref, p); err != nil && !work.IsRefusal(err) {
		return err
	}
	return nil
}

// recordHold makes the work say, in its state and in its journal, why the executor holds the open attempt of the
// execution request: detail is the reason ("capability_missing:<name>"), and an empty detail releases the hold. The
// reason is therefore read from the state, by the owner on the site and after a restart, and not from memory. It
// changes nothing when the work already says it, or when the attempt is no longer open. The change goes through the
// command path of the store, with a receipt, like every other change of a work.
func recordHold(ctx context.Context, store workstate.Store, clock ports.Clock, workID, executionRequestID, detail string) error {
	st, err := store.Load(ctx, workID)
	if err != nil {
		return fmt.Errorf("load work for a hold: %w", err)
	}
	var item work.Item
	found := false
	for _, a := range st.Attempts {
		if a.ExecutionRequestID != executionRequestID || a.Outcome != work.OutcomeOpen {
			continue
		}
		item, found = st.Item(a.ItemID)
		break
	}
	if !found || item.State != work.ItemRunning || item.WaitDetail == detail {
		return nil
	}
	ref := holdRef(executionRequestID, item.Revision, detail)
	in := work.HoldAttemptInput{CommandRef: ref, Origin: holdOrigin, ExecutionRequestID: executionRequestID, Detail: detail}
	p, err := bind("HoldAttempt", in, item.ID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.HoldAttempt(in)
	})
	if err != nil {
		return err
	}
	p = p.settle(settleEnv{ref: ref, origin: holdOrigin, nowMs: nowMs(clock)})
	if _, err := commit(ctx, store, workID, ref, p); err != nil && !work.IsRefusal(err) {
		return err
	}
	return nil
}
