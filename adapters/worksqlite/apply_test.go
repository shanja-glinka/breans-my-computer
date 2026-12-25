package worksqlite_test

import (
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

func TestApplyResultCommitGuardRollsBackOnChangedBinding(t *testing.T) {
	ctx := t.Context()
	dir := dataDir(t)
	store := openStore(t, dir)
	defer closeStore(t, store)
	registerSample(t, store)
	const exec, command = "ex-2", "result:ex-2:succeeded"
	if err := store.RecordRunID(ctx, exec, "run-current"); err != nil {
		t.Fatal(err)
	}
	state := sampleState()
	state.Work.ConfigRevision = "terminal-report-applied"
	guard := workstate.ResultCommitGuard{
		ExecutionRequestID: exec, RunID: "run-old", LockCurrent: func() func() { return func() {} },
	}
	if _, _, err := store.Apply(workstate.WithResultCommitGuard(ctx, guard), workID, command, "report-fp", fixedTransition(state, nil, nil)); !errors.Is(err, workstate.ErrSupersededResult) {
		t.Fatalf("apply with the old binding returned %v, want superseded result", err)
	}
	if _, found, err := store.Receipt(ctx, workID, command); err != nil || found {
		t.Fatalf("stale result receipt found = %v, error %v", found, err)
	}
	if got, err := store.Load(ctx, workID); err != nil || got.Work.ConfigRevision != sampleState().Work.ConfigRevision {
		t.Fatalf("stale result changed the revision to %q, error %v", got.Work.ConfigRevision, err)
	}
	guard.RunID = "run-current"
	const appliedRows = `SELECT COUNT(*) FROM works WHERE config_revision = 'terminal-report-applied'`
	var atLock, atUnlock int64 = -1, -1
	wakes := []<-chan struct{}{store.Changes(), store.PushChanges()}
	guard.LockCurrent = func() func() {
		// A separate connection sees only committed changes while the guard is held.
		atLock = countRows(t, dir, appliedRows)
		return func() {
			atUnlock = countRows(t, dir, appliedRows)
			for _, wake := range wakes {
				select {
				case <-wake:
					t.Error("a subscriber was notified before releasing the commit guard")
				default:
				}
			}
		}
	}
	if rec, got, err := store.Apply(workstate.WithResultCommitGuard(ctx, guard), workID, command, "report-fp", fixedTransition(state, nil, sampleOutgoing())); err != nil || !rec.Applied || got.Work.ConfigRevision != state.Work.ConfigRevision {
		t.Fatalf("apply with the current binding = %+v, revision %q, error %v", rec, got.Work.ConfigRevision, err)
	}
	if atLock != 0 || atUnlock != 1 {
		t.Fatalf("committed rows at guard entry = %d, at release = %d, want 0 then 1", atLock, atUnlock)
	}
	for _, wake := range wakes {
		select {
		case <-wake:
		default:
			t.Error("the committed result did not notify a subscriber after releasing the guard")
		}
	}
}
