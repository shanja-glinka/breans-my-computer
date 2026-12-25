package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// pushRounds bounds the pushes of one work in one pass, so a long journal does not hold the pass; the next pass
// goes on from the position Core confirmed.
const pushRounds = 8

// pushEnvelopeBytes reserves the bytes of the push body around its events: the version, the work id and the keys.
const pushEnvelopeBytes = 1 << 10

// PushOutcome tells what one push pass of a work did. Blocked is set when Core holds the work bound to another host,
// and the pass stops pushing it. Remote is the failure of Core that the next pass asks again.
type PushOutcome struct {
	Blocked bool
	Remote  error
}

// The pause after a refused push: it starts at refusedPauseMin, doubles with each refusal and stays at refusedPauseMax.
const (
	refusedPauseMin = time.Second
	refusedPauseMax = time.Minute
)

// PushEvents pushes the journal of one work to Core in consecutive batches from the position Core confirmed (IMPL-067
// B3b). An empty push is the keep-alive when nothing is new. An event written before the projection payload existed
// is preceded by a baseline, which the local journal writes instead of replaying old events. A binding mismatch makes
// the work registered again for this host and the push continues; a binding to another host blocks the work.
type PushEvents struct {
	journal   workstate.Journal
	registrar workstate.Registrar
	store     workstate.Store
	proj      workstate.Projector
	// memos, when set, holds the pushes of a work until its creation attempt is registered.
	memos           ports.CreationMemoReader
	creationClock   ports.Clock
	creationWriter  ports.CreationMemoWriter
	creationRetries sync.Map // work ID to the next reconciliation of its open attempt
	// refusalClock, when set, spaces the pushes of a work Core refused; refusals maps a work ID to its pause.
	refusalClock ports.Clock
	refusals     sync.Map
}

type refusal struct {
	since time.Time // the first refusal in a row
	next  time.Time
	pause time.Duration
}

// WithRefusalBackoff makes a push of a work that Core did not accept wait before it is sent again: one second, then twice as long
// with each failure up to one minute, and at once again after a push that goes through (IMPL-119).
func (uc *PushEvents) WithRefusalBackoff(clock ports.Clock) *PushEvents {
	uc.refusalClock = clock
	return uc
}

// waiting reports whether the pause of a refused work has not passed yet.
func (uc *PushEvents) waiting(workID string) bool {
	if uc.refusalClock == nil {
		return false
	}
	r, ok := uc.refusals.Load(workID)
	return ok && uc.refusalClock.Now().Before(r.(refusal).next)
}

// refused starts or lengthens the pause of a work after the failure err of a push, and reports to Core, with the next command
// poll, the events the work holds after pushed. unsent is the batch that was offered; an empty one holds nothing back, so no stall
// is reported for a keep-alive that failed.
func (uc *PushEvents) refused(workID string, unsent []workstate.JournalEvent, pushed, tail int64, err error) {
	if uc.refusalClock != nil {
		r := refusal{since: uc.refusalClock.Now(), pause: refusedPauseMin}
		if prev, ok := uc.refusals.Load(workID); ok {
			r.since, r.pause = prev.(refusal).since, min(2*prev.(refusal).pause, refusedPauseMax)
		}
		r.next = uc.refusalClock.Now().Add(r.pause)
		uc.refusals.Store(workID, r)
	}
	reporter, ok := uc.proj.(workstate.PushStallReporter)
	if !ok || len(unsent) == 0 {
		return
	}
	since, perr := time.Parse(time.RFC3339Nano, unsent[0].At)
	if perr != nil || !workbridgev1.ValidStallTime(since) {
		// The time of the event may be the very thing Core refuses: the stall is reported from its first refusal on rather than kept silent.
		r, ok := uc.refusals.Load(workID)
		if !ok {
			return
		}
		since = r.(refusal).since
	}
	reporter.ReportPushStall(workstate.PushStall{
		WorkID: workID, Events: max(tail-pushed, int64(len(unsent))), FirstSeq: unsent[0].Seq, Since: since.UTC(), Code: refusalCode(err),
	})
}

// settled ends the pause and the stall of a work after a push that went through, or once this host stops pushing it.
func (uc *PushEvents) settled(workID string) {
	uc.refusals.Delete(workID)
	if reporter, ok := uc.proj.(workstate.PushStallReporter); ok {
		reporter.ClearPushStall(workID)
	}
}

// refusalCode is the wire code of a failed push, and "unavailable" for a failure without one, such as a lost connection.
func refusalCode(err error) string {
	var we *wire.Error
	if errors.As(err, &we) && we.Code != "" {
		return string(we.Code)
	}
	return string(wire.CodeUnavailable)
}

// NewPushEvents wires the scenario to the journal of the works, the registrar, the state store and the link to Core.
func NewPushEvents(store workstate.Store, journal workstate.Journal, reg workstate.Registrar, proj workstate.Projector) *PushEvents {
	return &PushEvents{journal: journal, registrar: reg, store: store, proj: proj}
}

// WithCreationMemo makes a push wait for the registration of the work's creation attempt: while the memo of the work is open or
// abandoned, the pass sends nothing, because Core refuses the journal of a work it has not registered yet. A work with no memo is
// pushed as before. The registration itself marks the memo registered, and the next pass after it pushes the journal at once.
func (uc *PushEvents) WithCreationMemo(memos ports.CreationMemoReader) *PushEvents {
	uc.memos = memos
	return uc
}

// WithCreationReconciliation checks with Core for an already registered Work, including after a restart.
func (uc *PushEvents) WithCreationReconciliation(memos interface {
	ports.CreationMemoReader
	ports.CreationMemoWriter
}, clock ports.Clock,
) *PushEvents {
	uc.memos, uc.creationWriter, uc.creationClock = memos, memos, clock
	return uc
}

type creationRetry struct {
	attempt int64
	next    time.Time
	delay   time.Duration
}

func (uc *PushEvents) creationReady(ctx context.Context, workID string) (bool, error) {
	if uc.memos == nil {
		return true, nil
	}
	memo, known, err := uc.memos.CreationMemo(ctx, workID)
	if err != nil {
		return false, err
	}
	if !known || memo.State == ports.CreationRegistered {
		uc.creationRetries.Delete(workID)
		return true, nil
	}
	if memo.State != ports.CreationOpen || uc.creationClock == nil {
		uc.creationRetries.Delete(workID)
		return false, nil
	}
	now := uc.creationClock.Now()
	retry := creationRetry{attempt: memo.Attempt, delay: time.Second}
	if prev, ok := uc.creationRetries.Load(workID); ok {
		pending := prev.(creationRetry)
		if pending.attempt == memo.Attempt {
			if now.Before(pending.next) {
				return false, nil
			}
			retry.delay = min(2*pending.delay, time.Minute)
		}
	}
	// An empty probe confirms the same Work and binding without sending any journal events or
	// creating a Work whose direct registration has still to attach its continuation.
	answer, remote := uc.proj.PushEvents(ctx, workID, nil)
	if remote == nil && (answer.ConfirmedSeq < 0 || answer.ResyncFrom < 0) {
		remote = errors.New("invalid Core registration confirmation")
	}
	if remote == nil || errors.Is(remote, workstate.ErrBindingMismatch) {
		// Once Core confirms this Work belongs to this host, replay registration to recover
		// the container, limits and capabilities. The registrar saves those before the memo.
		st, err := uc.store.Load(ctx, workID)
		if err != nil {
			return false, err
		}
		remote = uc.registrar.Register(ctx, st.Work)
	}
	if errors.Is(remote, workstate.ErrBoundElsewhere) {
		uc.creationRetries.Delete(workID)
		return false, uc.creationWriter.AbandonCreation(ctx, workID, memo.Attempt)
	}
	if remote != nil {
		retry.next = uc.creationClock.Now().Add(retry.delay)
		uc.creationRetries.Store(workID, retry)
		return false, nil
	}
	confirmed, known, err := uc.memos.CreationMemo(ctx, workID)
	if err != nil {
		return false, err
	}
	uc.creationRetries.Delete(workID)
	return known && confirmed.State == ports.CreationRegistered, nil
}

// Execute runs one push pass of workID. A local error is returned and stops the caller; a remote failure is returned in
// the outcome, and the pass after it asks again.
func (uc *PushEvents) Execute(ctx context.Context, workID string) (PushOutcome, error) {
	st, err := uc.journal.Projection(ctx, workID)
	if err != nil {
		return PushOutcome{}, err
	}
	if st.LocalOnly {
		return PushOutcome{}, nil
	}
	if st.State == workstate.ProjectionBoundElsewhere {
		return PushOutcome{Blocked: true}, nil
	}
	if uc.waiting(workID) {
		return PushOutcome{}, nil
	}
	ready, err := uc.creationReady(ctx, workID)
	if err != nil || !ready {
		return PushOutcome{}, err
	}
	pushed := st.PushedSeq
	needBaseline := st.State == workstate.ProjectionBaseline
	reregistered := false
	for range pushRounds {
		if needBaseline {
			needBaseline = false
			if pushed, err = uc.baseline(ctx, workID); err != nil {
				return PushOutcome{}, err
			}
		}
		events, err := uc.journal.JournalEvents(ctx, workID, pushed+1, workbridgev1.MaxBatchEvents)
		if err != nil {
			return PushOutcome{}, err
		}
		batch, err := takeBatch(events)
		if err != nil {
			return PushOutcome{}, fmt.Errorf("size push of work %q: %w", workID, err)
		}
		if len(batch) > 0 && len(batch[0].Payload) == 0 {
			if pushed, err = uc.baseline(ctx, workID); err != nil {
				return PushOutcome{}, err
			}
			continue
		}
		if err := uc.checkProvenance(ctx, workID, batch); err != nil {
			return PushOutcome{}, err
		}
		tail, err := uc.journal.Tail(ctx, workID)
		if err != nil {
			return PushOutcome{}, err
		}
		// An empty push proves the journal was drained. If an event landed between the
		// scan and the tail read, read that event before offering a checkpoint.
		if len(batch) == 0 && tail > pushed {
			continue
		}
		ans, err := uc.proj.PushEvents(ctx, workID, batch)
		switch {
		case errors.Is(err, workstate.ErrBindingMismatch) && !reregistered:
			reregistered = true
			reg, err := uc.reregister(ctx, workID)
			if err != nil {
				return PushOutcome{}, err
			}
			if reg.blocked {
				uc.settled(workID)
				return PushOutcome{Blocked: true}, nil
			}
			if reg.remote != nil {
				uc.refused(workID, batch, pushed, tail, reg.remote)
				return PushOutcome{Remote: reg.remote}, nil
			}
			continue
		case errors.Is(err, workstate.ErrBoundElsewhere):
			if err := uc.journal.SetProjectionState(ctx, workID, workstate.ProjectionBoundElsewhere); err != nil {
				return PushOutcome{}, err
			}
			uc.settled(workID)
			return PushOutcome{Blocked: true}, nil
		case err != nil:
			uc.refused(workID, batch, pushed, tail, err)
			return PushOutcome{Remote: err}, nil
		}
		if err := checkCursor(ans, tail); err != nil {
			// A malformed answer of Core changes no local state; the next pass asks again.
			uc.refused(workID, batch, pushed, tail, err)
			return PushOutcome{Remote: err}, nil
		}
		if ans.NeedBaseline {
			// Core asks for a baseline: its epoch of the work is new, and it accepts nothing else first.
			if pushed, err = uc.baseline(ctx, workID); err != nil {
				return PushOutcome{}, err
			}
			continue
		}
		if ans.ResyncFrom > 0 {
			held, err := uc.held(ctx, workID, ans.ResyncFrom)
			if err != nil {
				return PushOutcome{}, err
			}
			if !held {
				// The event Core asks for is not held, or was written before the payload existed: only a baseline can
				// carry its state.
				if pushed, err = uc.baseline(ctx, workID); err != nil {
					return PushOutcome{}, err
				}
				continue
			}
			// The journal holds the event Core asks for, so the push continues from it and writes no baseline.
			pushed = ans.ResyncFrom - 1
		} else {
			pushed = ans.ConfirmedSeq
		}
		if err := uc.journal.SetPushedSeq(ctx, workID, pushed); err != nil {
			return PushOutcome{}, err
		}
		if ans.ResyncFrom == 0 {
			uc.settled(workID)
		}
		if len(batch) == 0 && ans.ResyncFrom == 0 {
			return PushOutcome{}, nil
		}
		if ans.ResyncFrom > 0 || ans.AwaitingJournalCheckpoint || pushed < batch[len(batch)-1].Seq || len(batch) < len(events) {
			continue
		}
		if len(events) < workbridgev1.MaxBatchEvents {
			return PushOutcome{}, nil
		}
	}
	return PushOutcome{}, nil
}

// checkCursor refuses an answer of Core whose positions do not fit the journal, whose last sequence is last: the
// confirmed sequence must lie in 0 to last, and the resync sequence in 0 to last+1 (0 meaning none). The answer is a
// failure of the remote call, so the caller returns it before any local state changes.
func checkCursor(ans workstate.PushAnswer, last int64) error {
	if ans.ConfirmedSeq < 0 || ans.ConfirmedSeq > last {
		return fmt.Errorf("core confirmed sequence %d, outside 0 to %d", ans.ConfirmedSeq, last)
	}
	if ans.ResyncFrom < 0 || ans.ResyncFrom > last+1 {
		return fmt.Errorf("core resync sequence %d, outside 0 to %d", ans.ResyncFrom, last+1)
	}
	return nil
}

// held reports whether the journal holds the event at seq with a payload, so that a push can continue from it. An
// event that was written before the payload existed, or that the journal no longer returns, is not held.
func (uc *PushEvents) held(ctx context.Context, workID string, seq int64) (bool, error) {
	events, err := uc.journal.JournalEvents(ctx, workID, seq, 1)
	if err != nil {
		return false, err
	}
	return len(events) == 1 && events[0].Seq == seq && len(events[0].Payload) > 0, nil
}

// registration is the result of registering a work again: blocked when Core holds the work bound to another host, which
// is stored as the projection state, or remote when Core does not confirm the registration.
type registration struct {
	blocked bool
	remote  error
}

// reregister registers the work again for this host with its current configuration, which Core accepts as the same
// binding with a newer generation. An error is a failure of the local store.
func (uc *PushEvents) reregister(ctx context.Context, workID string) (registration, error) {
	st, err := uc.store.Load(ctx, workID)
	if err != nil {
		return registration{}, fmt.Errorf("load work %q to register again: %w", workID, err)
	}
	err = uc.registrar.Register(ctx, st.Work)
	if err == nil {
		return registration{}, nil
	}
	if errors.Is(err, workstate.ErrBoundElsewhere) {
		if err := uc.journal.SetProjectionState(ctx, workID, workstate.ProjectionBoundElsewhere); err != nil {
			return registration{}, err
		}
		return registration{blocked: true}, nil
	}
	return registration{remote: err}, nil
}

// baseline writes the projection baseline of workID and sets the push position just before it. It returns that
// position.
func (uc *PushEvents) baseline(ctx context.Context, workID string) (int64, error) {
	start, err := uc.journal.WriteBaseline(ctx, workID)
	if err != nil {
		return 0, err
	}
	if err := uc.journal.SetPushedSeq(ctx, workID, start-1); err != nil {
		return 0, err
	}
	return start - 1, nil
}

// takeBatch returns the longest prefix of events that fits one push: at most workbridgev1.MaxBatchEvents events, and
// an encoded body of at most workbridgev1.MaxBatchBytes. The first event is always taken, so a single event larger
// than the bound goes alone. Sizes come from the encoder that sends the events.
func takeBatch(events []workstate.JournalEvent) ([]workstate.JournalEvent, error) {
	budget := workbridgev1.MaxBatchBytes - pushEnvelopeBytes
	size := 0
	n := 0
	for _, e := range events {
		if n >= workbridgev1.MaxBatchEvents {
			break
		}
		cost, err := encodedEventBytes(e)
		if err != nil {
			return nil, err
		}
		if n > 0 && size+cost > budget {
			break
		}
		size += cost
		n++
	}
	return events[:n], nil
}

// encodedEventBytes returns the encoded size of e in a push body, with the separator that follows it in the array. It
// encodes the event with the same structure and encoder that the bridge uses, so the bound holds for the body that is sent.
func encodedEventBytes(e workstate.JournalEvent) (int, error) {
	raw, err := json.Marshal(workbridgev1.Event{
		Seq: e.Seq, Kind: e.Kind, ItemID: e.ItemID, CommandRef: e.CommandRef, Origin: e.Origin,
		At: e.At, Payload: json.RawMessage(e.Payload), Digest: e.Digest,
	})
	if err != nil {
		return 0, fmt.Errorf("encode event %d: %w", e.Seq, err)
	}
	return len(raw) + 1, nil
}
