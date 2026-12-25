package workruntime

import (
	"context"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Tick reconsiders the waits of a work whose time came (IMPL-067 10B, INV-11). An item that waits with a condition
// always has a time to look at it again; at that time Tick makes the item ready, and the schedule starts its next
// attempt. The package work reads no clock, so the time is the one of the clock of the host, passed in the command.
type Tick struct {
	store          workstate.Store
	ids            ports.IDGenerator
	clock          ports.Clock
	deliveryChecks *ResultChecks
}

// WithProjectDeliveryChecks uses the pinned local monitor to notice delivery regressions.
func (uc *Tick) WithProjectDeliveryChecks(checks *ResultChecks) *Tick {
	uc.deliveryChecks = checks
	return uc
}

// NewTick wires the scenario to the store of the works, to the identifier generator and to the clock of the host.
func NewTick(store workstate.Store, ids ports.IDGenerator, clock ports.Clock) *Tick {
	return &Tick{store: store, ids: ids, clock: clock}
}

// maxTickBatches bounds the commands one pass of Execute writes, so a pass ends even when something keeps waits due. With
// work.MaxWakesPerTick it is more than a work can pile up in practice; the rest is for the next pass.
const maxTickBatches = 256

// SweepTelegram settles the Telegram grants of the work whose receipt is late or unknown (see sweepTelegramGrants). It is not part of
// Execute: the caller runs it on its own, so a failure of the sweep neither stops the due waits of the work nor those of the other works. A
// store that keeps no role tool calls has none to settle.
func (uc *Tick) SweepTelegram(ctx context.Context, workID string) error {
	tools, ok := uc.store.(workstate.RoleToolStore)
	if !ok || uc.clock == nil {
		return nil
	}
	return sweepTelegramGrants(ctx, uc.store, tools, uc.clock.Now(), workID)
}

// Execute reconsiders the waits of the work that are due now and returns the result of the last command. A work with no
// due wait is left alone: no command is written, so the tick of the reconciliation pass adds nothing to the journal or to
// the receipts of a work that waits for nothing, and the result is empty. The domain wakes at most work.MaxWakesPerTick
// waits in a command, so the waits that piled up (the computer was off) are woken command by command, each of which
// moves on at least one; a refusal ends the pass and is returned, and is not repeated within it (F4).
func (uc *Tick) Execute(ctx context.Context, workID string) (CommandResult, error) {
	if workID == "" {
		return CommandResult{}, fmt.Errorf("%w: a tick needs a work id", work.ErrInvalid)
	}
	if uc.clock == nil {
		return CommandResult{}, errors.New("workruntime: a tick needs a clock")
	}
	var last CommandResult
	for batch := range maxTickBatches {
		st, err := uc.store.Load(ctx, workID)
		if err != nil {
			return last, fmt.Errorf("load work %q: %w", workID, err)
		}
		now := nowMs(uc.clock)
		var delivery *work.ProjectDeliveryCheck
		if batch == 0 && uc.deliveryChecks != nil {
			delivery = uc.deliveryChecks.observeProjectDelivery(ctx, st, now, false)
		}
		if delivery == nil && !st.Due(now) {
			return last, nil
		}
		cmdID, err := uc.ids.NewID()
		if err != nil {
			return last, fmt.Errorf("new command id: %w", err)
		}
		in := work.TickInput{CommandRef: cmdID, Origin: threadcore.OriginSystem, NowMs: now, Delivery: delivery}
		p, err := bind("Tick", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.Tick(in)
		})
		if err != nil {
			return last, err
		}
		res, err := commit(ctx, uc.store, workID, cmdID, p)
		if err != nil {
			return res, err
		}
		if res.Receipt.LastSeq == 0 {
			// A command that changed nothing ends the pass: what is due is not something the domain can move on.
			return last, nil
		}
		last = res
	}
	return last, nil
}
