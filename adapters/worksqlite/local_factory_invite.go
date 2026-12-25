package worksqlite

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func (s *Store) inviteLocalAgent(ctx context.Context, tx *sql.Tx, sourceWorkID string, grant workstate.AgentPostGrant, draft workstate.LocalFactoryDraft) (workChange, error) {
	in := draft.Invite
	const created = `SELECT EXISTS (SELECT 1 FROM local_factory_receipts
		WHERE source_work_id = ? AND owner_id = ? AND participant_id = ? AND agent_id = ? AND kind = 'work' AND created_id = ?)`
	var owned bool
	if err := tx.QueryRowContext(ctx, created, sourceWorkID, grant.OwnerID, grant.ParticipantID, grant.AgentID, in.WorkID).Scan(&owned); err != nil {
		return noWorkChange, fmt.Errorf("read local invitation target provenance: %w", err)
	}
	if !owned {
		return noWorkChange, workstate.ErrAgentPostUnauthorized
	}
	if err := verifyLocalTeam(ctx, tx, sourceWorkID, grant, []work.Participant{in.Member}); err != nil {
		return noWorkChange, err
	}
	hook := &folderHook{guard: unusedLocalRevision(in.WorkID, in.Revision)}
	result, err := s.applyInTx(ctx, tx, in.WorkID, in.Revision, draft.Fingerprint, func(current work.State) (work.State, []work.Event, []work.Outgoing, error) {
		if !current.Work.LocalOnly || current.Work.OwnerID != grant.OwnerID || current.Stopped() {
			return current, nil, nil, workstate.ErrAgentPostUnauthorized
		}
		if current.Work.ConfigRevision != in.ExpectedRevision {
			return current, nil, nil, work.ErrStaleRevision
		}
		if slices.ContainsFunc(current.Work.Participants, func(p work.Participant) bool {
			return p.ID == in.Member.ID || p.AgentID == in.Member.AgentID
		}) {
			return current, nil, nil, fmt.Errorf("%w: the agent already belongs to that Work", work.ErrConflict)
		}
		if len(current.Work.Participants) >= workbridgev1.MaxParticipants {
			return current, nil, nil, fmt.Errorf("%w: the Work roster is full", work.ErrInvalid)
		}
		cfg := current.Work
		cfg.ConfigRevision = in.Revision
		cfg.Participants = append(slices.Clone(cfg.Participants), in.Member)
		next, events, out, err := current.Reconfigure(work.ReconfigureInput{CommandRef: in.Revision, Origin: threadcore.OriginAgent, Work: cfg})
		if err != nil {
			return current, nil, nil, err
		}
		next.Work.SessionRevision = current.Work.SessionGround()
		return next, events, out, nil
	}, hook, nil)
	if err != nil {
		return noWorkChange, err
	}
	return result.change, result.refusal
}
