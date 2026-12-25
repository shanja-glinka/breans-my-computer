package workruntime

import (
	"context"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// RebindRequest moves one work to this computer. CommandID names the move: the receipt the store keeps under it makes a
// repeated call return the first answer.
type RebindRequest struct {
	WorkID    string
	CommandID string
}

// RebindResult is the answer to one rebind: the receipt the store kept for the move. Its Replayed flag is set when an
// earlier call with the same command id already moved the work.
type RebindResult struct {
	Receipt workstate.Receipt
}

// Rebind moves a work to this computer as the owner's explicit action (IMPL-067 B3b R3). The owner runs it from the
// CLI (workcore rebind) or sends it as a site command; no other path binds a work bound elsewhere. The move registers
// the work with Core for this host, and a work whose journal holds it bound elsewhere starts a fresh baseline. The
// receipt of the command is written last, so a lost answer leads to a repeated registration only.
type Rebind struct {
	mover *rebindMove
	store workstate.Store
}

// NewRebind wires the scenario to the store of the works, its journal and the link to Core.
func NewRebind(store workstate.Store, journal workstate.Journal, proj workstate.Projector) *Rebind {
	return &Rebind{mover: &rebindMove{store: store, journal: journal, proj: proj}, store: store}
}

// Execute moves req.WorkID to this computer under req.CommandID. A work that is not registered is refused with
// workstate.ErrUnknownWork before Core is called. A refusal of Core is returned as a *workstate.RefusedError, and any
// other failure of Core is returned as it is; both leave the command without a receipt, so the same call is made
// again. An error of the local store is returned too.
func (uc *Rebind) Execute(ctx context.Context, req RebindRequest) (RebindResult, error) {
	if err := checkIDs(req.WorkID, req.CommandID); err != nil {
		return RebindResult{}, err
	}
	st, err := uc.store.Load(ctx, req.WorkID)
	if err != nil {
		return RebindResult{}, err
	}
	rec, remote, err := uc.mover.move(ctx, req.WorkID, req.CommandID, st.Work)
	if err != nil {
		return RebindResult{}, err
	}
	if remote != nil {
		return RebindResult{}, remote
	}
	return RebindResult{Receipt: rec}, nil
}

// rebindMove is the rebind logic that the CLI and the site command share. It is not an entry point of its own: the
// callers load the work and map its results.
type rebindMove struct {
	store   workstate.Store
	journal workstate.Journal
	proj    workstate.Projector
}

// rebindFingerprint is the payload whose fingerprint identifies a rebind command in the receipts.
type rebindFingerprint struct {
	CommandRef string `json:"commandRef"`
	WorkID     string `json:"workId"`
}

// move registers w for this host under commandRef and records the receipt of the command. A receipt already stored under
// commandRef returns it with Replayed set and calls nothing; another payload under that reference is an error that
// matches workstate.ErrFingerprintMismatch. A failure of Core is returned as remote, and nothing is written for it. An
// error of the local store is returned as err. When the journal holds the work bound elsewhere, the move sets the
// baseline state before it records the receipt, so the next push starts with a fresh baseline.
func (m *rebindMove) move(ctx context.Context, workID, commandRef string, w work.Work) (rec workstate.Receipt, remote, err error) {
	if w.LocalOnly {
		return rec, nil, fmt.Errorf("%w: a local Work cannot be rebound through Core", work.ErrForbidden)
	}
	fp, err := fingerprint("SiteRebind", rebindFingerprint{CommandRef: commandRef, WorkID: workID})
	if err != nil {
		return rec, nil, err
	}
	stored, done, err := m.journal.Receipt(ctx, workID, commandRef)
	if err != nil {
		return rec, nil, err
	}
	if done {
		if stored.Fingerprint != fp {
			return rec, nil, workstate.ErrFingerprintMismatch
		}
		stored.Replayed = true
		return stored, nil, nil
	}
	status, err := m.journal.Projection(ctx, workID)
	if err != nil {
		return rec, nil, err
	}
	memos, usesMemo := m.store.(interface {
		ports.CreationMemoReader
		ports.CreationMemoWriter
	})
	var memo ports.CreationMemo
	var known bool
	if usesMemo {
		memo, known, err = memos.CreationMemo(ctx, workID)
		if err != nil {
			return rec, nil, err
		}
	}
	if err := m.proj.Rebind(ctx, w); err != nil {
		return rec, err, nil
	}
	if status.State == workstate.ProjectionBoundElsewhere || (known && memo.State == ports.CreationAbandoned) {
		if err := m.journal.SetProjectionState(ctx, workID, workstate.ProjectionBaseline); err != nil {
			return rec, nil, err
		}
	}
	if known && memo.State != ports.CreationRegistered {
		if err := memos.RegisteredCreation(ctx, workID, memo.Attempt); err != nil {
			return rec, nil, err
		}
	}
	rec, _, err = m.store.Apply(ctx, workID, commandRef, fp, noopTransition)
	if err != nil {
		return rec, nil, fmt.Errorf("record rebind of work %q: %w", workID, err)
	}
	if !known || memo.State == ports.CreationRegistered {
		if waker, ok := m.journal.(interface{ WakePushes() }); ok {
			waker.WakePushes()
		}
	}
	return rec, nil, nil
}
