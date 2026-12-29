package worksqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// writeCommand writes what one command changed inside its transaction. Rows that
// did not change are not written again, texts that are written once are inserted
// once and never updated, and the journal and the outbox only grow. Every event of
// the command carries payload, the encoded entities the command changed, written at now.
func writeCommand(ctx context.Context, tx *sql.Tx, workID string, prev work.State, registered bool, next work.State, events []work.Event, outgoing []work.Outgoing, payload []byte, now time.Time) (workChange, error) {
	if err := writeCommandState(ctx, tx, workID, prev, registered, next); err != nil {
		return noWorkChange, err
	}
	if err := insertEvents(ctx, tx, workID, events, payload, now); err != nil {
		return noWorkChange, err
	}
	if err := beginAssistantFences(ctx, tx, prev, next, outgoing); err != nil {
		return noWorkChange, err
	}
	if next.Work.LocalOnly {
		// Owner stops are observed and confirmed by the scoped local executor.
		// The host's connected executor never receives this Work's requests.
		for _, command := range outgoing {
			if command.Kind != work.OutgoingCancel {
				return noWorkChange, fmt.Errorf("local work %q produced a remote outbox request", workID)
			}
		}
	} else {
		if err := insertOutbox(ctx, tx, workID, outgoing); err != nil {
			return noWorkChange, err
		}
	}
	if len(events) > 0 || !next.Work.LocalOnly && len(outgoing) > 0 {
		return journalChange, nil
	}
	return noWorkChange, nil
}

func writeCommandState(ctx context.Context, tx *sql.Tx, workID string, prev work.State, registered bool, next work.State) error {
	if err := writeWork(ctx, tx, prev, registered, next); err != nil {
		return err
	}
	if err := syncTrial(ctx, tx, workID, registered, prev.Trial, next.Trial); err != nil {
		return err
	}
	if err := syncProject(ctx, tx, workID, prev.Project, next.Project); err != nil {
		return err
	}
	if err := syncItems(ctx, tx, workID, prev.Items, next.Items); err != nil {
		return err
	}
	if err := syncAttempts(ctx, tx, workID, prev.Attempts, next.Attempts); err != nil {
		return err
	}
	if err := syncMessages(ctx, tx, workID, prev.Messages, next.Messages); err != nil {
		return err
	}
	if err := syncFiles(ctx, tx, workID, prev.Files, next.Files); err != nil {
		return err
	}
	if err := syncOutFiles(ctx, tx, workID, prev.OutFiles, next.OutFiles); err != nil {
		return err
	}
	if err := syncQuestions(ctx, tx, workID, prev.Questions, next.Questions); err != nil {
		return err
	}
	if err := syncPeerMessages(ctx, tx, workID, prev.PeerMessages, next.PeerMessages); err != nil {
		return err
	}
	if err := syncConditions(ctx, tx, workID, prev.Conditions, next.Conditions); err != nil {
		return err
	}
	if err := syncSignals(ctx, tx, workID, prev.Signals, next.Signals); err != nil {
		return err
	}
	if err := syncHold(ctx, tx, workID, prev.Hold, next.Hold); err != nil {
		return err
	}
	if err := syncProgress(ctx, tx, workID, prev.Progress, next.Progress); err != nil {
		return err
	}
	if err := syncStatus(ctx, tx, workID, prev.Status, next.Status); err != nil {
		return err
	}
	if err := syncContinuation(ctx, tx, workID, prev.Continuation, next.Continuation); err != nil {
		return err
	}
	if err := syncResource(ctx, tx, workID, prev.Resource, next.Resource); err != nil {
		return err
	}
	if err := syncProjectPaths(ctx, tx, prev, next); err != nil {
		return err
	}
	if err := syncExchanges(ctx, tx, workID, prev.Exchanges, next.Exchanges); err != nil {
		return err
	}
	if err := syncDecisions(ctx, tx, workID, prev.Decisions, next.Decisions); err != nil {
		return err
	}
	if err := syncBatchMarks(ctx, tx, workID, prev.BatchMarks, next.BatchMarks); err != nil {
		return err
	}
	return nil
}

// writeStopped writes the sequence of the event that stopped the whole work (work.State.StoppedSeq) when it changed.
func writeStopped(ctx context.Context, tx *sql.Tx, prev, next work.State) error {
	if prev.StoppedSeq == next.StoppedSeq {
		return nil
	}
	if _, err := tx.ExecContext(ctx, setStoppedSQL, next.StoppedSeq, next.Work.ID); err != nil {
		return fmt.Errorf("write the stop of the work: %w", err)
	}
	return nil
}

// writeWork inserts the work on its registration and afterwards writes only the
// changed configuration, the changed participants and the sequence.
func writeWork(ctx context.Context, tx *sql.Tx, prev work.State, registered bool, next work.State) error {
	w := next.Work
	if !registered {
		if _, err := tx.ExecContext(ctx, insertWorkSQL, w.ID, w.OwnerID, w.RepresentativeID, w.ConfigRevision,
			w.Limits.MaxParallelPerParticipant, w.Limits.MaxAttempts, w.Limits.MaxReviewRounds, next.NextSeq,
			w.Limits.InboxTurnsPerHour, w.Limits.ReconsiderMinMs, w.Limits.ReconsiderMaxMs, w.Limits.ContinuesPerItem,
			w.Limits.ProviderDeferralMs, w.Limits.CooperatorTurnsPerHour, w.Limits.NoProgressTurns, w.Limits.AmbientTurnsPerHour,
			w.Limits.AnswerWindowMs, w.Limits.ClaimWaitMs, w.Limits.SessionBudgetTokens, w.Limits.SessionPressurePercent, sessionParticipantsColumn(w.Limits), w.LocalOnly, w.LocalCooperatorID); err != nil {
			return fmt.Errorf("insert work: %w", err)
		}
		if err := insertParticipants(ctx, tx, w); err != nil {
			return err
		}
		if err := writeStopped(ctx, tx, work.State{}, next); err != nil {
			return err
		}
		return insertWorkRoles(ctx, tx, w)
	}
	if err := writeStopped(ctx, tx, prev, next); err != nil {
		return err
	}
	if prev.Work.ConfigRevision != w.ConfigRevision {
		// A later return to this revision must not restore credentials granted before the change.
		if _, err := tx.ExecContext(ctx, `DELETE FROM agent_post_grants WHERE work_id = ?`, w.ID); err != nil {
			return fmt.Errorf("revoke agent post grants on work reconfiguration: %w", err)
		}
	}
	if !workScalarsEqual(prev.Work, w) || prev.NextSeq != next.NextSeq {
		if _, err := tx.ExecContext(ctx, updateWorkSQL, w.OwnerID, w.RepresentativeID, w.ConfigRevision,
			w.Limits.MaxParallelPerParticipant, w.Limits.MaxAttempts, w.Limits.MaxReviewRounds, next.NextSeq,
			w.Limits.InboxTurnsPerHour, w.Limits.ReconsiderMinMs, w.Limits.ReconsiderMaxMs, w.Limits.ContinuesPerItem,
			w.Limits.ProviderDeferralMs, w.Limits.CooperatorTurnsPerHour, w.Limits.NoProgressTurns, w.Limits.AmbientTurnsPerHour,
			w.Limits.AnswerWindowMs, w.Limits.ClaimWaitMs, w.SessionPolicy, w.Limits.SessionBudgetTokens, w.Limits.SessionPressurePercent, sessionParticipantsColumn(w.Limits), w.SessionRevision, w.LocalOnly, w.LocalCooperatorID, w.ID); err != nil {
			return fmt.Errorf("update work: %w", err)
		}
	}
	if !work.ParticipantsEqual(prev.Work.Participants, w.Participants) {
		// Role and grant rows belong to their participant, so they are replaced with the participants.
		if _, err := tx.ExecContext(ctx, deleteParticipantRoleGrantsSQL, w.ID); err != nil {
			return fmt.Errorf("replace participant role grants: %w", err)
		}
		if _, err := tx.ExecContext(ctx, deleteParticipantRolesSQL, w.ID); err != nil {
			return fmt.Errorf("replace participant roles: %w", err)
		}
		if _, err := tx.ExecContext(ctx, deleteParticipantsSQL, w.ID); err != nil {
			return fmt.Errorf("replace participants: %w", err)
		}
		if err := insertParticipants(ctx, tx, w); err != nil {
			return err
		}
	} else if err := syncInboxCursors(ctx, tx, prev.Work, w); err != nil {
		return err
	}
	if !slices.Equal(prev.Work.Roles, w.Roles) {
		if _, err := tx.ExecContext(ctx, deleteWorkRolesSQL, w.ID); err != nil {
			return fmt.Errorf("replace work roles: %w", err)
		}
		return insertWorkRoles(ctx, tx, w)
	}
	return nil
}

// insertParticipants writes the participants of w in their order, each with its default role and its roles.
func insertParticipants(ctx context.Context, tx *sql.Tx, w work.Work) error {
	for pos, p := range w.Participants {
		if _, err := tx.ExecContext(ctx, insertParticipantSQL, w.ID, pos, p.ID, p.AgentID, p.DefaultRole, string(p.Kind), p.InboxCursor); err != nil {
			return fmt.Errorf("insert participant %q: %w", p.ID, err)
		}
		for rpos, role := range p.Roles {
			if _, err := tx.ExecContext(ctx, insertParticipantRoleSQL, w.ID, pos, rpos, role); err != nil {
				return fmt.Errorf("insert role of participant %q: %w", p.ID, err)
			}
		}
		for gpos, grant := range p.RoleGrants {
			capabilities := grant.Capabilities
			if capabilities == nil {
				capabilities = []string{}
			}
			raw, err := json.Marshal(capabilities)
			if err != nil {
				return fmt.Errorf("encode capabilities of role grant %q: %w", grant.Key, err)
			}
			if _, err := tx.ExecContext(ctx, insertParticipantRoleGrantSQL, w.ID, pos, gpos, grant.Key, grant.Workspace, string(raw)); err != nil {
				return fmt.Errorf("insert role grant %q of participant %q: %w", grant.Key, p.ID, err)
			}
		}
	}
	return nil
}

// syncInboxCursors writes the inbox cursor of every participant whose position moved. The cursor is a running position
// of the participant and not configuration, so the comparison of two configurations ignores it and it is written here.
// The participant lists are equal, so a position in one is the same participant in the other.
func syncInboxCursors(ctx context.Context, tx *sql.Tx, prev, next work.Work) error {
	for pos, p := range next.Participants {
		if pos < len(prev.Participants) && prev.Participants[pos].InboxCursor == p.InboxCursor {
			continue
		}
		if _, err := tx.ExecContext(ctx, updateInboxCursorSQL, p.InboxCursor, next.ID, pos); err != nil {
			return fmt.Errorf("update inbox cursor of participant %q: %w", p.ID, err)
		}
	}
	return nil
}

// insertWorkRoles writes the role policy of w in its order.
func insertWorkRoles(ctx context.Context, tx *sql.Tx, w work.Work) error {
	for pos, r := range w.Roles {
		if _, err := tx.ExecContext(ctx, insertWorkRoleSQL, w.ID, pos, r.Key, r.ReviewBy, boolInt(r.Duty), r.TakeoverBy, boolInt(r.BatchCheck), r.DevelopmentStep); err != nil {
			return fmt.Errorf("insert role %q of work %q: %w", r.Key, w.ID, err)
		}
	}
	return nil
}

// syncItems writes the items that are new or changed. The goal of an item is
// written once and is refused when it changes, except when the same transition moves the revision of the item: that is the
// rewrite of the goal of a task nobody started (work.State.Retask, IMPL-070, D-126), which is the one operation that changes a
// goal and always moves the revision. A transition that removes an item is refused too,
// because the journal refers to every item.
func syncItems(ctx context.Context, tx *sql.Tx, workID string, prev, next []work.Item) error {
	index := make(map[string]int, len(prev))
	for i, it := range prev {
		index[it.ID] = i
	}
	present := make(map[string]bool, len(next))
	for _, it := range next {
		present[it.ID] = true
	}
	for _, it := range prev {
		if !present[it.ID] {
			return fmt.Errorf("worksqlite: item %q left work %q", it.ID, workID)
		}
	}
	for pos, it := range next {
		i, known := index[it.ID]
		if !known {
			if err := insertItem(ctx, tx, workID, pos, it); err != nil {
				return err
			}
			continue
		}
		if prev[i].Goal != it.Goal {
			if it.Revision <= prev[i].Revision {
				return fmt.Errorf("worksqlite: goal of item %q changed; a goal is written once", it.ID)
			}
			if _, err := tx.ExecContext(ctx, updateGoalSQL, it.Goal, workID, it.ID); err != nil {
				return fmt.Errorf("rewrite goal of item %q: %w", it.ID, err)
			}
		}
		if i != pos || !itemEqual(prev[i], it) {
			if err := updateItem(ctx, tx, workID, pos, it); err != nil {
				return err
			}
		}
	}
	return nil
}

// insertItem writes a new item, its goal and its dependencies.
func insertItem(ctx context.Context, tx *sql.Tx, workID string, pos int, it work.Item) error {
	pin, err := encodeMerge(it.Merge)
	if err != nil {
		return fmt.Errorf("encode the versions item %q combines: %w", it.ID, err)
	}
	returned, err := encodeReturn(it.Return)
	if err != nil {
		return fmt.Errorf("encode the return of item %q: %w", it.ID, err)
	}
	if _, err := tx.ExecContext(ctx, insertItemSQL, workID, it.ID, pos, it.AuthorID, it.LeadID, it.AssigneeID,
		it.AddressedTo, it.ParentID, it.SourceMessageID, it.HandoverTo, string(it.State),
		string(it.WaitReason), it.FailureReason, it.Revision, it.AcceptedSeq, it.Generation, it.Attempts,
		it.Role, it.ReviewOf, it.FixOf, it.WaitDetail,
		string(it.Kind), it.RequestMessageID, it.Continues, it.Condition, it.ReconsiderAtMs,
		it.ObservesItemID, it.ObserveSinceSeq, it.ObserveUpToSeq, it.QueueRole, it.QueuedAtMs, encodeAfter(it.After), boolInt(it.Takeover), it.ReviewHeld, boolInt(it.RenewSession),
		it.ReportOf, it.AnswerOf, it.RetriedGeneration, it.RetriedSeq, boolInt(it.CooperatorRetried), it.Replaces, it.MergeOf, pin, returned); err != nil {
		return fmt.Errorf("insert item %q: %w", it.ID, err)
	}
	if _, err := tx.ExecContext(ctx, insertGoalSQL, workID, it.ID, it.Goal); err != nil {
		return fmt.Errorf("insert goal of item %q: %w", it.ID, err)
	}
	return insertDependencies(ctx, tx, workID, it)
}

// updateItem rewrites the mutable columns of a changed item and its dependencies.
// The goal is in item_goals and is not touched here (syncItems rewrites it when a transition rewrites it).
func updateItem(ctx context.Context, tx *sql.Tx, workID string, pos int, it work.Item) error {
	pin, err := encodeMerge(it.Merge)
	if err != nil {
		return fmt.Errorf("encode the versions item %q combines: %w", it.ID, err)
	}
	returned, err := encodeReturn(it.Return)
	if err != nil {
		return fmt.Errorf("encode the return of item %q: %w", it.ID, err)
	}
	if _, err := tx.ExecContext(ctx, updateItemSQL, pos, it.AuthorID, it.LeadID, it.AssigneeID,
		it.AddressedTo, it.ParentID, it.SourceMessageID, it.HandoverTo, string(it.State),
		string(it.WaitReason), it.FailureReason, it.Revision, it.AcceptedSeq, it.Generation, it.Attempts,
		it.Role, it.ReviewOf, it.FixOf, it.WaitDetail,
		string(it.Kind), it.RequestMessageID, it.Continues, it.Condition, it.ReconsiderAtMs,
		it.ObservesItemID, it.ObserveSinceSeq, it.ObserveUpToSeq, it.QueueRole, it.QueuedAtMs, encodeAfter(it.After), boolInt(it.Takeover), it.ReviewHeld, boolInt(it.RenewSession),
		it.ReportOf, it.AnswerOf, it.RetriedGeneration, it.RetriedSeq, boolInt(it.CooperatorRetried), it.Replaces, it.MergeOf, pin, returned, workID, it.ID); err != nil {
		return fmt.Errorf("update item %q: %w", it.ID, err)
	}
	if _, err := tx.ExecContext(ctx, deleteDependenciesSQL, workID, it.ID); err != nil {
		return fmt.Errorf("replace dependencies of %q: %w", it.ID, err)
	}
	return insertDependencies(ctx, tx, workID, it)
}

// insertDependencies writes the dependencies of it in their order.
func insertDependencies(ctx context.Context, tx *sql.Tx, workID string, it work.Item) error {
	for pos, dep := range it.DependsOn {
		if _, err := tx.ExecContext(ctx, insertDependencySQL, workID, it.ID, pos, dep); err != nil {
			return fmt.Errorf("insert dependency of %q: %w", it.ID, err)
		}
	}
	return nil
}

// syncAttempts writes the attempts that are new or changed. A result is written once
// with its attempt, so a result that changes or disappears is refused. A transition
// that removes an attempt from the history is refused too.
func syncAttempts(ctx context.Context, tx *sql.Tx, workID string, prev, next []work.Attempt) error {
	index := make(map[string]int, len(prev))
	for i, at := range prev {
		index[at.ID] = i
	}
	present := make(map[string]bool, len(next))
	for _, at := range next {
		present[at.ID] = true
	}
	for _, at := range prev {
		if !present[at.ID] {
			return fmt.Errorf("worksqlite: attempt %q left work %q", at.ID, workID)
		}
	}
	for pos, at := range next {
		i, known := index[at.ID]
		if !known {
			if err := insertAttempt(ctx, tx, workID, pos, at); err != nil {
				return err
			}
			if err := insertSnapshot(ctx, tx, workID, at); err != nil {
				return err
			}
			if at.Result != nil {
				if err := insertResult(ctx, tx, workID, at.ID, *at.Result); err != nil {
					return err
				}
			}
			continue
		}
		if prev[i].Snapshot != at.Snapshot {
			return fmt.Errorf("worksqlite: snapshot of attempt %q changed; a snapshot is written once", at.ID)
		}
		if i != pos || !attemptScalarsEqual(prev[i], at) {
			if err := updateAttempt(ctx, tx, workID, pos, at); err != nil {
				return err
			}
		}
		if resultEqual(prev[i].Result, at.Result) {
			continue
		}
		if prev[i].Result != nil {
			return fmt.Errorf("worksqlite: result of attempt %q changed; a result is written once", at.ID)
		}
		if err := insertResult(ctx, tx, workID, at.ID, *at.Result); err != nil {
			return err
		}
	}
	return nil
}

// insertAttempt writes a new attempt. The unique keys reject a second attempt of
// one generation or one execution request.
func insertAttempt(ctx context.Context, tx *sql.Tx, workID string, pos int, at work.Attempt) error {
	handoffText, err := encodeHandoff(at.Handoff)
	if err != nil {
		return fmt.Errorf("insert attempt %q: %w", at.ID, err)
	}
	if _, err := tx.ExecContext(ctx, insertAttemptSQL, workID, at.ID, pos, at.ItemID, at.Generation,
		at.ExecutionRequestID, at.ParticipantID, string(at.Outcome), at.RawOutput, at.StartedAtMs, boolInt(at.StaleConditions),
		at.FailureReason, at.RefusalCode, handoffText, at.Continuation, at.ContextTokens, at.OutputTokens, boolInt(at.IdleLimit), string(at.ReconciledOutcome)); err != nil {
		return fmt.Errorf("insert attempt %q: %w", at.ID, err)
	}
	return nil
}

// insertSnapshot writes the snapshot frozen with a new attempt. It is never updated afterwards.
func insertSnapshot(ctx context.Context, tx *sql.Tx, workID string, at work.Attempt) error {
	s := at.Snapshot
	if _, err := tx.ExecContext(ctx, insertSnapshotSQL, workID, at.ID, s.ConfigRevision, s.Role, boolInt(s.Schema), s.Context,
		s.SchemaKind, s.InboxUpTo, s.ConditionsUpTo, s.EventsUpTo, s.SessionKey, s.ResumeAfter, s.SessionDelta, s.SessionRenewed, s.SessionRevision, boolInt(s.Development), s.PressureFrom, boolInt(s.ProjectRead)); err != nil {
		return fmt.Errorf("insert snapshot of attempt %q: %w", at.ID, err)
	}
	return nil
}

// updateAttempt rewrites a changed attempt.
func updateAttempt(ctx context.Context, tx *sql.Tx, workID string, pos int, at work.Attempt) error {
	handoffText, err := encodeHandoff(at.Handoff)
	if err != nil {
		return fmt.Errorf("update attempt %q: %w", at.ID, err)
	}
	if _, err := tx.ExecContext(ctx, updateAttemptSQL, pos, at.ItemID, at.Generation, at.ExecutionRequestID,
		at.ParticipantID, string(at.Outcome), at.RawOutput, at.StartedAtMs, boolInt(at.StaleConditions), at.FailureReason, at.RefusalCode, handoffText, at.Continuation, at.ContextTokens, at.OutputTokens, boolInt(at.IdleLimit), string(at.ReconciledOutcome), workID, at.ID); err != nil {
		return fmt.Errorf("update attempt %q: %w", at.ID, err)
	}
	return nil
}

// insertResult writes the result of the attempt attemptID with its evidence in order.
func insertResult(ctx context.Context, tx *sql.Tx, workID, attemptID string, res work.Result) error {
	var delivery sql.NullString
	if res.Delivery != nil {
		raw, err := json.Marshal(res.Delivery)
		if err != nil {
			return fmt.Errorf("encode project delivery of attempt %q: %w", attemptID, err)
		}
		delivery = sql.NullString{String: string(raw), Valid: true}
	}
	if _, err := tx.ExecContext(ctx, insertResultSQL, workID, attemptID, res.ItemID, res.AttemptID,
		res.SubmittedBy, res.Text, res.ServiceAction, delivery, boolInt(res.ToPerson)); err != nil {
		return fmt.Errorf("insert result of attempt %q: %w", attemptID, err)
	}
	for pos, value := range res.Evidence {
		if _, err := tx.ExecContext(ctx, insertEvidenceSQL, workID, attemptID, pos, value); err != nil {
			return fmt.Errorf("insert evidence of attempt %q: %w", attemptID, err)
		}
	}
	return nil
}

// syncMessages writes the messages that are new. A message is written once; when it
// is later linked to an item or flagged for clarification, only those two columns are
// updated. Any other change, and a removal, is refused.
func syncMessages(ctx context.Context, tx *sql.Tx, workID string, prev, next []work.Message) error {
	index := make(map[string]int, len(prev))
	for i, m := range prev {
		index[m.ID] = i
	}
	present := make(map[string]bool, len(next))
	for _, m := range next {
		present[m.ID] = true
	}
	for _, m := range prev {
		if !present[m.ID] {
			return fmt.Errorf("worksqlite: message %q left work %q", m.ID, workID)
		}
	}
	for pos, m := range next {
		i, known := index[m.ID]
		if !known {
			if err := insertMessage(ctx, tx, workID, pos, m); err != nil {
				return err
			}
			continue
		}
		if i != pos || !messageWrittenOnce(prev[i], m) {
			return fmt.Errorf("worksqlite: message %q changed beyond its link to an item", m.ID)
		}
		if prev[i].ItemID == m.ItemID && prev[i].NeedsClarification == m.NeedsClarification {
			continue
		}
		if _, err := tx.ExecContext(ctx, updateMessageLinkSQL, m.ItemID, boolInt(m.NeedsClarification),
			workID, m.ID); err != nil {
			return fmt.Errorf("update link of message %q: %w", m.ID, err)
		}
	}
	return nil
}

// syncFiles writes the files that are new, in order, and the one change a file has: from pending to delivered or failed, once. Any
// other change, and a removal, is refused.
func syncFiles(ctx context.Context, tx *sql.Tx, workID string, prev, next []work.MessageFile) error {
	if len(prev) > len(next) {
		return fmt.Errorf("worksqlite: a file left work %q", workID)
	}
	for pos, f := range next {
		if pos < len(prev) {
			p := prev[pos]
			if p == f {
				continue
			}
			settled := p.State == work.FilePending && f.State != work.FilePending
			p.State, p.Reason, f.State, f.Reason = "", "", "", ""
			if !settled || p != f {
				return fmt.Errorf("worksqlite: file %q changed beyond its settling", f.ID)
			}
			if _, err := tx.ExecContext(ctx, updateFileSQL, string(next[pos].State), next[pos].Reason, workID, next[pos].ID); err != nil {
				return fmt.Errorf("update file %q: %w", next[pos].ID, err)
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, insertFileSQL, workID, f.ID, pos, f.MessageID, f.Name, f.ContentType, f.Bytes, f.SHA256, string(f.State), f.Reason, f.Of, f.VoiceDurationMs, f.VoiceOwn); err != nil {
			return fmt.Errorf("insert file %q: %w", f.ID, err)
		}
	}
	return nil
}

// syncOutFiles writes the outbound files that are new, in order, and the one change a file has: from announced to stored or failed,
// once. Any other change, and a removal, is refused.
func syncOutFiles(ctx context.Context, tx *sql.Tx, workID string, prev, next []work.OutFile) error {
	if len(prev) > len(next) {
		return fmt.Errorf("worksqlite: an outbound file left work %q", workID)
	}
	for pos, f := range next {
		if pos < len(prev) {
			p := prev[pos]
			if p == f {
				continue
			}
			settled := p.State == work.OutFileAnnounced && f.State != work.OutFileAnnounced
			p.State, p.Reason, f.State, f.Reason = "", "", "", ""
			if !settled || p != f {
				return fmt.Errorf("worksqlite: outbound file %q changed beyond its settling", f.ID)
			}
			if _, err := tx.ExecContext(ctx, updateOutFileSQL, string(next[pos].State), next[pos].Reason, workID, next[pos].ID); err != nil {
				return fmt.Errorf("update outbound file %q: %w", next[pos].ID, err)
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, insertOutFileSQL, workID, f.ID, pos, string(f.TextKind), f.TextID, f.Ordinal, f.Name, f.ContentType, f.Bytes, f.SHA256, f.SourceID, string(f.State), f.Reason); err != nil {
			return fmt.Errorf("insert outbound file %q: %w", f.ID, err)
		}
	}
	return nil
}

// insertMessage writes a new message in its position.
func insertMessage(ctx context.Context, tx *sql.Tx, workID string, pos int, m work.Message) error {
	reply := ""
	if m.Reply != nil {
		encoded, err := json.Marshal(m.Reply)
		if err != nil {
			return fmt.Errorf("encode reply context of message %q: %w", m.ID, err)
		}
		reply = string(encoded)
	}
	if _, err := tx.ExecContext(ctx, insertMessageSQL, workID, m.ID, pos, m.AuthorID, m.AddressedTo,
		m.ReplyToQuestionID, m.Text, m.ItemID, m.Seq, boolInt(m.NeedsClarification), reply, m.SourceSheetID); err != nil {
		return fmt.Errorf("insert message %q: %w", m.ID, err)
	}
	return nil
}

// syncQuestions writes the questions that are new. A question's text is written
// once, with its offered answers; when it gains its answer only answer_message_id is updated. Any other change,
// and a removal, is refused.
func syncQuestions(ctx context.Context, tx *sql.Tx, workID string, prev, next []work.Question) error {
	index := make(map[string]int, len(prev))
	for i, q := range prev {
		index[q.ID] = i
	}
	present := make(map[string]bool, len(next))
	for _, q := range next {
		present[q.ID] = true
	}
	for _, q := range prev {
		if !present[q.ID] {
			return fmt.Errorf("worksqlite: question %q left work %q", q.ID, workID)
		}
	}
	for pos, q := range next {
		i, known := index[q.ID]
		if !known {
			sheet, relaySheet := q.Sheet, ""
			if q.AddressedTo != "" && !q.ToPerson {
				sheet, relaySheet = "", q.Sheet
			}
			if _, err := tx.ExecContext(ctx, insertQuestionSQL, workID, q.ID, pos, q.ItemID, q.AskedBy, q.Text,
				q.AnswerMessageID, q.AddressedTo, boolInt(q.ToPerson), q.Seq, q.AskedAtMs, encodeOptions(q.Options), q.AnsweredSeq, sheet, relaySheet,
				boolInt(q.Choice), q.ServiceAction, encodeServiceParams(q.ServiceParams)); err != nil {
				return fmt.Errorf("insert question %q: %w", q.ID, err)
			}
			continue
		}
		old := prev[i]
		if i != pos || old.ItemID != q.ItemID || old.AskedBy != q.AskedBy || old.Text != q.Text ||
			old.AddressedTo != q.AddressedTo || old.ToPerson != q.ToPerson || old.Seq != q.Seq || old.AskedAtMs != q.AskedAtMs ||
			!slices.Equal(old.Options, q.Options) || old.Sheet != q.Sheet || old.Choice != q.Choice || old.ServiceAction != q.ServiceAction ||
			!slices.Equal(old.ServiceParams, q.ServiceParams) {
			return fmt.Errorf("worksqlite: question %q changed beyond its answer", q.ID)
		}
		if old.AnswerMessageID == q.AnswerMessageID && old.AnsweredSeq == q.AnsweredSeq {
			continue
		}
		if _, err := tx.ExecContext(ctx, updateQuestionAnswerSQL, q.AnswerMessageID, q.AnsweredSeq, workID, q.ID); err != nil {
			return fmt.Errorf("update answer of question %q: %w", q.ID, err)
		}
	}
	return nil
}

// syncPeerMessages writes the messages between participants that are new. A message is written once and never changes,
// and a change or a removal is refused.
func syncPeerMessages(ctx context.Context, tx *sql.Tx, workID string, prev, next []work.PeerMessage) error {
	if len(prev) > len(next) {
		return fmt.Errorf("worksqlite: a peer message left work %q", workID)
	}
	for pos, m := range next {
		if pos < len(prev) {
			if !peerMessageEqual(prev[pos], m) {
				return fmt.Errorf("worksqlite: peer message %q changed; a message is written once", m.ID)
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, insertPeerMessageSQL, workID, m.ID, pos, m.From, m.To, string(m.Kind), m.Text,
			m.ItemID, m.ReplyTo, m.QuestionID, m.Seq, m.ForAnswer, m.ServiceAction, encodeServiceParams(m.ServiceParams)); err != nil {
			return fmt.Errorf("insert peer message %q: %w", m.ID, err)
		}
	}
	return nil
}

// syncConditions writes the conditions that are new. A condition is written once and never changes, and a change or a
// removal is refused.
func syncConditions(ctx context.Context, tx *sql.Tx, workID string, prev, next []work.Condition) error {
	if len(prev) > len(next) {
		return fmt.Errorf("worksqlite: a condition left work %q", workID)
	}
	for pos, c := range next {
		if pos < len(prev) {
			if prev[pos] != c {
				return fmt.Errorf("worksqlite: condition %q changed; a condition is written once", c.ID)
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, insertConditionSQL, workID, c.ID, pos, c.RootItemID, c.MessageID, c.Interpretation, c.AuthorID, c.Seq, c.ExecutionRequestID); err != nil {
			return fmt.Errorf("insert condition %q: %w", c.ID, err)
		}
	}
	return nil
}

// syncSignals writes the signals that are new. A signal is written once and never changes, and a change or a removal is
// refused.
func syncSignals(ctx context.Context, tx *sql.Tx, workID string, prev, next []work.Signal) error {
	if len(prev) > len(next) {
		return fmt.Errorf("worksqlite: a signal left work %q", workID)
	}
	for pos, g := range next {
		if pos < len(prev) {
			if prev[pos] != g {
				return fmt.Errorf("worksqlite: signal %q changed; a signal is written once", g.ID)
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, insertSignalSQL, workID, g.ID, pos, string(g.Kind), g.ItemID, g.BasisSeq, g.To, g.Detail, g.Seq); err != nil {
			return fmt.Errorf("insert signal %q: %w", g.ID, err)
		}
	}
	return nil
}

// syncHold writes the hold of the whole work when it changed: a new or later hold replaces the row and the end of the hold
// deletes it.
func syncHold(ctx context.Context, tx *sql.Tx, workID string, prev, next *work.WorkHold) error {
	if holdEqual(prev, next) {
		return nil
	}
	if next == nil {
		if _, err := tx.ExecContext(ctx, deleteHoldSQL, workID); err != nil {
			return fmt.Errorf("delete the hold of work %q: %w", workID, err)
		}
		return nil
	}
	if _, err := tx.ExecContext(ctx, upsertHoldSQL, workID, next.Reason, next.UntilMs, next.Seq); err != nil {
		return fmt.Errorf("write the hold of work %q: %w", workID, err)
	}
	return nil
}

// syncProgress writes the progress of the cooperator when it changed.
func syncProgress(ctx context.Context, tx *sql.Tx, workID string, prev, next *work.CoopProgress) error {
	if progressEqual(prev, next) {
		return nil
	}
	if next == nil {
		if _, err := tx.ExecContext(ctx, deleteProgressSQL, workID); err != nil {
			return fmt.Errorf("delete the progress of work %q: %w", workID, err)
		}
		return nil
	}
	kinds := make([]string, 0, len(next.Kinds))
	for _, k := range next.Kinds {
		kinds = append(kinds, string(k))
	}
	if _, err := tx.ExecContext(ctx, upsertProgressSQL, workID, next.Idle, boolInt(next.Paused), strings.Join(kinds, ","), next.LastAttempt, next.MovedSeq,
		next.ReviewItem, next.ReviewPrep, boolInt(next.Escalated), boolInt(next.OwnerPaused)); err != nil {
		return fmt.Errorf("write the progress of work %q: %w", workID, err)
	}
	return nil
}

// syncStatus writes the status of the work when it changed. A status is never deleted: the row is replaced by the next
// version, so a next state without a status after a state with one is a broken transition.
func syncStatus(ctx context.Context, tx *sql.Tx, workID string, prev, next *work.WorkStatus) error {
	if statusEqual(prev, next) {
		return nil
	}
	if next == nil {
		return fmt.Errorf("worksqlite: the status of work %q cannot be removed", workID)
	}
	if _, err := tx.ExecContext(ctx, upsertStatusSQL, workID, next.Version, next.Text, next.BasisSeq, next.AuthorID, next.AtMs); err != nil {
		return fmt.Errorf("write the status of work %q: %w", workID, err)
	}
	return nil
}

// syncContinuation writes the continuation of the work once, when it is attached. A continuation is never changed or removed: a next state
// that differs from a previous one that had it is a broken transition.
func syncContinuation(ctx context.Context, tx *sql.Tx, workID string, prev, next *work.Continuation) error {
	switch {
	case prev == nil && next == nil, prev != nil && next != nil && *prev == *next:
		return nil
	case prev != nil:
		return fmt.Errorf("worksqlite: the continuation of work %q cannot change", workID)
	}
	if _, err := tx.ExecContext(ctx, insertContinuationSQL, workID, next.SourceWorkID, next.SourceTitle, next.NoteDigest, next.BranchRef, next.BaseCommit, next.AttachedAtMs, next.Text); err != nil {
		return fmt.Errorf("write the continuation of work %q: %w", workID, err)
	}
	return nil
}

// syncDecisions writes the entries of the journal that are new and the removal of the ones that went. An entry is written once: the text, the
// source and the time never change, an entry never comes back from removal, and none leaves the list, so any other difference is a broken transition.
func syncDecisions(ctx context.Context, tx *sql.Tx, workID string, prev, next []work.Decision) error {
	if len(prev) > len(next) {
		return fmt.Errorf("worksqlite: a decision left work %q", workID)
	}
	for pos, d := range next {
		if pos < len(prev) && reflect.DeepEqual(prev[pos], d) {
			continue
		}
		roots, err := json.Marshal(d.Roots)
		if err != nil {
			return err
		}
		if pos >= len(prev) {
			if _, err := tx.ExecContext(ctx, insertDecisionSQL, workID, pos, d.ID, d.Text, d.SourceMessageID, d.AtMs, boolInt(d.Inherited), boolInt(d.Removed), d.RemovedAtMs, d.Kind, d.Key, d.Basis, d.Quote, d.SourceWorkID, d.SourceTitle, d.OwnerID, string(roots), d.RemovedBy); err != nil {
				return fmt.Errorf("insert decision %q: %w", d.ID, err)
			}
			continue
		}
		p := prev[pos]
		if p.Kind == work.KindDoneWhen {
			unchanged := d
			unchanged.AtMs, unchanged.Removed, unchanged.RemovedAtMs, unchanged.Roots, unchanged.RemovedBy = p.AtMs, p.Removed, p.RemovedAtMs, p.Roots, p.RemovedBy
			if !reflect.DeepEqual(unchanged, p) || d.AtMs < p.AtMs || len(d.Roots) < len(p.Roots) || !slices.Equal(d.Roots[:len(p.Roots)], p.Roots) {
				return fmt.Errorf("project condition %q changed its source", d.ID)
			}
			if _, err := tx.ExecContext(ctx, updateConditionSQL, d.AtMs, boolInt(d.Removed), d.RemovedAtMs, string(roots), d.RemovedBy, workID, pos); err != nil {
				return fmt.Errorf("update project condition %q: %w", d.ID, err)
			}
			continue
		}
		whole := d
		whole.Removed, whole.RemovedAtMs = p.Removed, p.RemovedAtMs
		if !reflect.DeepEqual(whole, p) || p.Removed || !d.Removed {
			return fmt.Errorf("worksqlite: decision %q changed; an entry is written once and only removed afterwards", d.ID)
		}
		if _, err := tx.ExecContext(ctx, removeDecisionSQL, d.RemovedAtMs, workID, pos); err != nil {
			return fmt.Errorf("remove decision %q: %w", d.ID, err)
		}
	}
	return nil
}

// syncBatchMarks writes the marks of the batches that are new or changed (IMPL-072 A7). A mark keeps its place and is never removed.
func syncBatchMarks(ctx context.Context, tx *sql.Tx, workID string, prev, next []work.BatchMark) error {
	if len(prev) > len(next) {
		return fmt.Errorf("worksqlite: a mark of a batch left work %q", workID)
	}
	for pos, m := range next {
		if pos < len(prev) && prev[pos] == m {
			continue
		}
		if pos < len(prev) && prev[pos].BatchID != m.BatchID {
			return fmt.Errorf("worksqlite: the mark of batch %q moved in work %q", m.BatchID, workID)
		}
		if _, err := tx.ExecContext(ctx, upsertBatchMarkSQL, workID, m.BatchID, pos, m.Outcome, m.Digest, m.Detail, m.Seq); err != nil {
			return fmt.Errorf("write the mark of batch %q: %w", m.BatchID, err)
		}
	}
	return nil
}

// syncResource writes the resource of the work when it changed. A resource is never removed.
func syncResource(ctx context.Context, tx *sql.Tx, workID string, prev, next *work.Resource) error {
	if resourceEqual(prev, next) {
		return nil
	}
	if next == nil {
		return fmt.Errorf("worksqlite: the resource of work %q cannot be removed", workID)
	}
	f := next.Facts
	result := ""
	if next.Result != (work.BoxResult{}) {
		raw, err := json.Marshal(next.Result)
		if err != nil {
			return fmt.Errorf("encode the result of work %q: %w", workID, err)
		}
		result = string(raw)
	}
	if _, err := tx.ExecContext(ctx, upsertResourceSQL, workID, next.Kind, next.Generation, string(next.State), f.Path, f.GitDir, f.Branch, f.BaseCommit,
		signedOf(f.RepoDev), signedOf(f.RepoIno), signedOf(f.DirDev), signedOf(f.DirIno), next.Blocked, next.Last.ID, next.Last.Kind, next.Last.Outcome, next.Last.Reason, boolInt(next.AutoRelease), result); err != nil {
		return fmt.Errorf("write the resource of work %q: %w", workID, err)
	}
	return nil
}

// insertEvents appends the journal events of a command in their order. Every event carries the same payload, so the
// state the command made is visible from any of its events, and each event keeps its own digest.
func insertEvents(ctx context.Context, tx *sql.Tx, workID string, events []work.Event, payload []byte, now time.Time) error {
	at := nowText(now)
	for _, ev := range events {
		row := journalRow{
			Seq: ev.Seq, Kind: string(ev.Kind), ItemID: ev.ItemID, CommandRef: ev.CommandRef,
			Origin: string(ev.Origin), At: at, Payload: payload,
		}
		if err := appendJournalRow(ctx, tx, workID, row); err != nil {
			return err
		}
	}
	return nil
}

// insertOutbox appends the outgoing requests of a command in their order. Every
// request names the work the command applies to, which checkNext has verified.
func insertOutbox(ctx context.Context, tx *sql.Tx, workID string, outgoing []work.Outgoing) error {
	for _, o := range outgoing {
		if _, err := tx.ExecContext(ctx, insertOutboxSQL, workID, string(o.Kind), o.ExecutionRequestID,
			o.ItemID, o.Generation, o.ParticipantID); err != nil {
			return fmt.Errorf("insert outbox request %q: %w", o.ExecutionRequestID, err)
		}
	}
	return nil
}

// insertReceipt stores the receipt of a command with its time in UTC.
func insertReceipt(ctx context.Context, tx *sql.Tx, r workstate.Receipt) error {
	if _, err := tx.ExecContext(ctx, insertReceiptSQL, r.WorkID, r.CommandID, r.Fingerprint, boolInt(r.Applied),
		r.Refusal, r.FirstSeq, r.LastSeq, r.At.UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("insert receipt of command %q: %w", r.CommandID, err)
	}
	return nil
}

// boolInt returns 1 for true and 0 for false, the stored form of a flag.
func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
