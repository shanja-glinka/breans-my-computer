package hostworker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TurnProof is the host's own proof of the end of an interrupted turn (IMPL-059 B7). After
// a restart the journal still holds attempts whose model run was assembled under a derived
// launcher turn id and never delivered a final receipt. Their unit may still run, so
// Orchestrator keeps the session in needs_recovery with the allowance held until some receipt
// of that attempt arrives. TurnProof stops each unit through the launcher, takes the
// launcher's completion proof (a stopped unit, or a turn with an absence mark) and records
// the `process_gone` receipt in the journal, which the ordinary replay delivers.
//
// It proves only what the journal lists as provable: never an attempt that has a final
// receipt, never one without the v1 mark, never a probe, a work session or an instrumental
// task, and never an attempt that is running in this process: the journal lists a record
// without the interrupted-dispatch receipt only until it is recovered, which happens before
// the worker serves anything.
type TurnProof struct {
	// Journal is the host journal; it records the proof as a receipt.
	Journal ports.TurnProofJournal
	// Stop kills the unit of one launcher turn and returns nil only when its end is proven.
	Stop func(turn string) error
	// Hold records an unproven stop against the principal; nil holds nothing.
	Hold RecoveryHolder
	Log  *slog.Logger
	// Interval is the wait between the repeated passes of [TurnProof.Repeat]; zero means 30 s.
	Interval time.Duration

	// held names the turns whose principal this pass has put under a hold, so a repeated refusal
	// does not write the same hold again. The passes run one after another (Prove, then Repeat).
	held map[string]bool
}

// Prove is the startup pass. Every provable attempt is stopped and proven; a proof that is
// refused holds the principal of the attempt (the unit may still use its login folder) and
// leaves the record to Recover, which closes it as dispatch_interrupted with the proof
// pending. It runs before the journal is recovered, the legacy login is migrated and the
// holds are retried, so the worker serves nothing next to an unproven unit.
//
// When the journal cannot be listed, nobody knows which principals own an unfinished unit, so
// Prove returns the error and the startup refuses to go on: nothing is admitted next to units
// that might still run (fail closed). The process is started again by its supervisor.
func (p *TurnProof) Prove(ctx context.Context) error {
	if err := p.pass(ctx); err != nil {
		return fmt.Errorf("interrupted turns cannot be listed: %w", err)
	}
	return nil
}

// Repeat retries the proofs that were owed after Prove, every Interval, until ctx ends. A
// stop that is refused holds its principal here as well, whatever the earlier passes saw: a
// record that Recover closed as interrupted is listed only now, and its unit is as unproven as
// any other. A listing that fails is only retried, because every principal that an earlier
// pass listed is already held.
func (p *TurnProof) Repeat(ctx context.Context) {
	every := p.Interval
	if every <= 0 {
		every = 30 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		_ = p.pass(ctx) // a failed listing is logged by the pass and retried at the next tick
	}
}

// pass stops and proves every listed turn once. It returns the listing error and nothing else:
// a refused stop is held and logged, a lost journal write is logged.
func (p *TurnProof) pass(ctx context.Context) error {
	turns, err := p.Journal.ProvableTurns(ctx)
	if err != nil {
		p.Log.WarnContext(ctx, "turn proofs not listed", event(EventTurnProofsNotListed), slog.Any("error", err))
		return err
	}
	for _, t := range turns {
		if ctx.Err() != nil {
			return nil
		}
		if err := p.Stop(t.Turn); err != nil {
			p.refused(ctx, t, err)
			continue
		}
		delete(p.held, t.Turn)
		switch err := p.Journal.TurnGone(ctx, t.AttemptID, t.Fence); {
		case err == nil:
			p.Log.InfoContext(ctx, "turn end proven: its process is gone", event(EventTurnEndProven), slog.String("attempt", t.AttemptID), slog.String("turn", t.Turn))
		case errors.Is(err, ports.ErrTurnNotProvable):
			// A final receipt appeared first: that receipt is delivered, not process_gone.
		default:
			p.Log.WarnContext(ctx, "process_gone not recorded", event(EventTurnGoneNotRecorded), slog.String("attempt", t.AttemptID), slog.Any("error", err))
		}
	}
	return nil
}

// refused logs a stop that is not proven and holds the principal of the turn once.
func (p *TurnProof) refused(ctx context.Context, t ports.ProvableTurn, err error) {
	attrs := []any{slog.String("attempt", t.AttemptID), slog.String("turn", t.Turn), slog.String("reason", "stop_unproven")}
	if errors.Is(err, ports.ErrProofStoreFull) {
		// The launcher cannot mark another absence: every proof fails until it reboots.
		attrs = append(attrs, event(EventTurnProofStoreFull), slog.String("cause", "absence_mark_store_full"))
		p.Log.ErrorContext(ctx, "launcher absence mark store full: no turn can be proven until a reboot", attrs...)
	} else {
		attrs = append(attrs, event(EventTurnEndUnproven))
		p.Log.WarnContext(ctx, "turn end not proven", attrs...)
	}
	if p.Hold == nil || t.PrincipalID == "" || p.held[t.Turn] {
		return
	}
	if p.held == nil {
		p.held = map[string]bool{}
	}
	p.held[t.Turn] = true
	p.Hold.Unproven(ctx, t.PrincipalID, &ports.RecoveryError{Turn: t.Turn})
}
