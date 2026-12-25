package worksqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// ObserveAssistantState saves a matching broker observation. A nonempty nativeTurnID must
// come from the authenticated running-state adapter or from the terminal of this observation.
func (s *Store) ObserveAssistantState(ctx context.Context, expected workleasev1.Attempt, state workleasev1.LocalState, nativeTurnID string) error {
	if wire.CheckVersion(state.V) != nil || state.Validate() != nil || state.Attempt != expected ||
		nativeTurnID != "" && (!workleasev1.ValidIDs(nativeTurnID) || state.Stage != workleasev1.Running && state.Terminal == nil) {
		return workleasev1.ErrInvalid
	}
	body, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	change, err := s.recordAssistantObservation(ctx, tx, expected, state, nativeTurnID, body)
	if err != nil {
		return err
	}
	return s.commitWork(tx, change)
}

func (s *Store) recordAssistantObservation(ctx context.Context, tx *sql.Tx, expected workleasev1.Attempt, state workleasev1.LocalState, nativeTurnID string, body []byte) (workChange, error) {
	a, err := readAssistantAttempt(ctx, tx, expected.ExecutionRequestID)
	if err != nil {
		return noWorkChange, err
	}
	if err := checkAssistantObservation(a, state, nativeTurnID); err != nil {
		return noWorkChange, err
	}
	if a.host != nil && state.Version <= a.host.Version {
		return noWorkChange, nil
	}
	terminal, err := assistantTerminalBody(a, state.Terminal)
	if err != nil {
		return noWorkChange, err
	}
	if nativeTurnID == "" {
		nativeTurnID = a.nativeID
	}
	if state.Terminal != nil && state.Terminal.NativeTurnID != "" {
		nativeTurnID = state.Terminal.NativeTurnID
	}
	closed := state.Terminal != nil && state.Terminal.EndState != workleasev1.OutcomeUnknown
	_, err = tx.ExecContext(ctx, `UPDATE assistant_attempts SET host_state = ?, native_turn_id = ?,
		start_pending = 0, terminal = COALESCE(?, terminal), process_closed = ? WHERE execution_id = ?`,
		body, nativeTurnID, terminal, closed, expected.ExecutionRequestID)
	if err != nil {
		return noWorkChange, err
	}
	if state.Terminal == nil || a.terminal != nil || a.finalKey != nil {
		return deliveryChange, nil
	}
	change, err := s.applyAssistantPhysicalFailure(ctx, tx, a, *state.Terminal, terminal)
	if change == noWorkChange {
		change = deliveryChange
	}
	return change, err
}

func (s *Store) applyAssistantPhysicalFailure(ctx context.Context, tx *sql.Tx, a assistantAttempt, terminal workleasev1.LocalTerminalV1, body []byte) (workChange, error) {
	scope, err := readAssistantScope(ctx, tx, a.start.Scope.WorkID)
	if err != nil {
		return noWorkChange, err
	}
	if scope.body != a.start.Scope || scope.stopEpoch != a.start.StopEpoch {
		// Physical settlement cannot confirm that publication and helpers closed.
		return noWorkChange, nil
	}
	if err := assistantAttemptUncancelled(ctx, tx, a.start); err != nil {
		if errors.Is(err, ErrAssistantScope) {
			return noWorkChange, nil
		}
		return noWorkChange, err
	}
	outcome := work.OutcomeFailed
	if terminal.EndState == workleasev1.OutcomeUnknown || terminal.EndState == workleasev1.Stopped {
		outcome = work.OutcomeUnknownEffect
	}
	digest := workleasev1.Digest(body)
	ref := "assistant-physical:" + digest
	if terminal.ProviderLimitUntil != "" {
		return s.applyAssistantProviderLimit(ctx, tx, a, terminal, ref, digest)
	}
	result, err := s.applyInTx(ctx, tx, a.start.Scope.WorkID, ref, digest, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return st.FailAttempt(work.FailAttemptInput{
			CommandRef: ref, Origin: threadcore.OriginSystem,
			ExecutionRequestID: a.start.ExecutionRequestID, Outcome: outcome, Reason: string(terminal.EndState),
		})
	}, nil, nil)
	return result.change, errors.Join(err, result.refusal)
}

// applyAssistantProviderLimit records a terminal that the provider CLI ended at the limit of its login (IMPL-084 D-192). It is
// the same command the core takes for a turn of the Work (LimitAttempt): the work holds until the reset, and the attempt ends as
// limited without spending an attempt when the turn had no effect, or as an unknown effect awaiting reconciliation otherwise.
func (s *Store) applyAssistantProviderLimit(ctx context.Context, tx *sql.Tx, a assistantAttempt, terminal workleasev1.LocalTerminalV1, ref, digest string) (workChange, error) {
	until, err := time.Parse(time.RFC3339, terminal.ProviderLimitUntil)
	if err != nil {
		return noWorkChange, workleasev1.ErrInvalid
	}
	reason := work.WorkHoldProviderLimit + ":" + until.UTC().Truncate(time.Second).Format(time.RFC3339)
	result, err := s.applyInTx(ctx, tx, a.start.Scope.WorkID, ref, digest, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return st.LimitAttempt(work.LimitAttemptInput{
			CommandRef: ref, Origin: threadcore.OriginSystem, ExecutionRequestID: a.start.ExecutionRequestID,
			Reason: reason, UntilMs: max(until.UnixMilli(), 0), NowMs: s.clock.Now().UnixMilli(),
		})
	}, nil, nil)
	return result.change, errors.Join(err, result.refusal)
}

func checkAssistantObservation(a assistantAttempt, state workleasev1.LocalState, nativeTurnID string) error {
	if state.Attempt != a.start.Attempt || state.Intent != nil && state.Intent.InputID != a.start.InputID ||
		nativeTurnID != "" && a.nativeID != "" && nativeTurnID != a.nativeID {
		return ErrAssistantConflict
	}
	if a.host == nil || state.Version < a.host.Version {
		return nil
	}
	if state.Version == a.host.Version {
		if !sameAssistantJSON(state, a.host) || nativeTurnID != "" && nativeTurnID != a.nativeID {
			return ErrAssistantConflict
		}
		return nil
	}
	if assistantStageRank(state.Stage) < assistantStageRank(a.host.Stage) ||
		a.host.Intent != nil && state.Terminal == nil && !sameAssistantJSON(a.host.Intent, state.Intent) {
		return ErrAssistantConflict
	}
	return nil
}

func assistantStageRank(stage workleasev1.Stage) int {
	switch stage {
	case workleasev1.Accepted:
		return 1
	case workleasev1.Starting:
		return 2
	case workleasev1.Running:
		return 3
	case workleasev1.Terminal, workleasev1.StoppedBeforeStart:
		return 4
	}
	return 0
}

func assistantTerminalBody(a assistantAttempt, report *workleasev1.LocalTerminalV1) ([]byte, error) {
	if report == nil {
		return nil, nil
	}
	if report.EndState == workleasev1.NotStarted && a.nativeID != "" ||
		report.NativeTurnID != "" && a.nativeID != "" && report.NativeTurnID != a.nativeID ||
		report.FinalActionKey != nil && (a.finalKey == nil || *report.FinalActionKey != *a.finalKey || report.FinalDigest != a.finalDigest) ||
		report.EndState == workleasev1.NoFinalAction && a.finalKey != nil {
		return nil, ErrAssistantConflict
	}
	if prev := a.terminal; prev != nil {
		if report.ReportRevision < prev.ReportRevision || !terminalMayAdvance(*prev, *report) ||
			report.ReportRevision == prev.ReportRevision && !sameAssistantJSON(prev, report) {
			return nil, ErrAssistantConflict
		}
	}
	return json.Marshal(report)
}

func terminalMayAdvance(before, after workleasev1.LocalTerminalV1) bool {
	if before.EndState != workleasev1.OutcomeUnknown && before.EndState != after.EndState ||
		before.NativeTurnID != "" && after.NativeTurnID != before.NativeTurnID ||
		before.FinalActionKey != nil && !sameAssistantJSON(before.FinalActionKey, after.FinalActionKey) ||
		before.FinalDigest != "" && before.FinalDigest != after.FinalDigest ||
		before.ObservedUsage.Known && !sameAssistantJSON(before.ObservedUsage, after.ObservedUsage) {
		return false
	}
	return true
}

func sameAssistantJSON(a, b any) bool {
	first, err := json.Marshal(a)
	if err != nil {
		return false
	}
	second, err := json.Marshal(b)
	return err == nil && bytes.Equal(first, second)
}
