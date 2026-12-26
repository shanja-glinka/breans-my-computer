package worksqlite

import (
	"context"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// SetCoop records that Core announced the cooperation protocol (work_coop_v1) in the answer to the registration of the
// work (IMPL-067 10B, K117). It only ever sets the flag: a repeated call changes nothing, and no registration or new
// revision of the work clears it, because the journal of the work may already hold records an older Core cannot read. The
// next load of the work carries Work.Coop. A work that is not registered has no row and is left as it is.
func (s *Store) SetCoop(ctx context.Context, workID string) error {
	if workID == "" {
		return errors.New("worksqlite: work id is required")
	}
	if _, err := s.db.ExecContext(ctx, setCoopSQL, workID); err != nil {
		return fmt.Errorf("record the cooperation of work %q: %w", workID, err)
	}
	return nil
}

// SetFilesOut records that Core announced work_files_out_v1 in the answer to the registration of the work: it takes the files of the texts of
// agents. It only ever sets the flag; a work that is not registered has no row and is left as it is.
func (s *Store) SetFilesOut(ctx context.Context, workID string) error {
	if workID == "" {
		return errors.New("worksqlite: work id is required")
	}
	if _, err := s.db.ExecContext(ctx, setFilesOutSQL, workID); err != nil {
		return fmt.Errorf("record the files of agents of work %q: %w", workID, err)
	}
	return nil
}

// SetResources records that Core announced work_resources_v1 in the answer to the registration of the work: it knows the action schema coop2 of
// the cooperator and the resource of the work. It only ever sets the flag; a work that is not registered has no row and is left as it is.
func (s *Store) SetResources(ctx context.Context, workID string) error {
	if workID == "" {
		return errors.New("worksqlite: work id is required")
	}
	if _, err := s.db.ExecContext(ctx, setResourcesSQL, workID); err != nil {
		return fmt.Errorf("record the resources of work %q: %w", workID, err)
	}
	return nil
}

// SetDecisions records that Core announced work_decisions_v1 in the answer to the registration of the work: it reads the journal of decisions and knows
// the action schema coop3 of the cooperator (IMPL-071, D-147). It only ever sets the flag; a work that is not registered has no row and is left as it is.
func (s *Store) SetDecisions(ctx context.Context, workID string) error {
	if workID == "" {
		return errors.New("worksqlite: work id is required")
	}
	if _, err := s.db.ExecContext(ctx, setDecisionsSQL, workID); err != nil {
		return fmt.Errorf("record the decisions of work %q: %w", workID, err)
	}
	return nil
}

// SetHandoff records that Core announced work_handoff_v1 in the answer to the registration of the work: it knows the action schemas v3 and coop4,
// whose turns leave a handoff (IMPL-072, D-148). It only ever sets the flag; a work that is not registered has no row and is left as it is.
func (s *Store) SetHandoff(ctx context.Context, workID string) error {
	if workID == "" {
		return errors.New("worksqlite: work id is required")
	}
	if _, err := s.db.ExecContext(ctx, setHandoffSQL, workID); err != nil {
		return fmt.Errorf("record the handoff of work %q: %w", workID, err)
	}
	return nil
}

// SetEngineer records the engineering contract Core confirmed for the Work.
func (s *Store) SetEngineer(ctx context.Context, workID string) error {
	if workID == "" {
		return errors.New("worksqlite: work id is required")
	}
	if _, err := s.db.ExecContext(ctx, setEngineerSQL, workID); err != nil {
		return fmt.Errorf("record the engineering contract of work %q: %w", workID, err)
	}
	return nil
}

// SetTaskSession records that Core announced work_task_session_v1 in the answer to the registration of the work: the turns of one participant on
// one task go on in one native session on this computer (IMPL-072 A1, D-148). It only ever sets the flag.
func (s *Store) SetTaskSession(ctx context.Context, workID string) error {
	if workID == "" {
		return errors.New("worksqlite: work id is required")
	}
	if _, err := s.db.ExecContext(ctx, setTaskSessionSQL, workID); err != nil {
		return fmt.Errorf("record the task session of work %q: %w", workID, err)
	}
	return nil
}

// SetExchange records the latest answer of Core about the audience of the work (work:exchange-audience, IMPL-072 A8, D-148 item 9): allowed turns
// the exchange with the other works of the owner on this computer on, anything else turns it off. Unlike the other announcements of Core it is
// set and cleared, because the members of the conversation of a work change; a work not in the store changes nothing.
func (s *Store) SetExchange(ctx context.Context, workID string, allowed bool) error {
	if workID == "" {
		return errors.New("worksqlite: work id is required")
	}
	flag := 0
	if allowed {
		flag = 1
	}
	if _, err := s.db.ExecContext(ctx, setExchangeSQL, flag, workID, flag); err != nil {
		return fmt.Errorf("record the exchange of work %q: %w", workID, err)
	}
	return nil
}

// SetServiceLimits records the limits of the policy Core froze for the work (IMPL-067 10E-0, K89, K120), taken from the
// answer to the registration. It writes the ten limits of the policy (the claim wait of the board of tasks, IMPL-070, D-126, included) and the
// settings of the session of a task (IMPL-072, D-148) and nothing else, and only while Core has not
// announced the cooperation for the work (SetCoop follows the first confirmed registration): after that a call changes
// nothing, so the limits of a work are the ones of its first registration whatever a later answer says. A limit below zero
// or reconsideration bounds out of order, with the defaults of the domain in place of zero values (work.Limits.CheckFlow),
// are refused. A work that is not registered has no row and is left as it is.
func (s *Store) SetServiceLimits(ctx context.Context, workID string, l work.Limits) error {
	if workID == "" {
		return errors.New("worksqlite: work id is required")
	}
	if err := l.CheckFlow(); err != nil {
		// The order of the reconsideration bounds is judged with the defaults of the domain in place of zero values.
		return fmt.Errorf("worksqlite: the limits of work %q are not valid: %w", workID, err)
	}
	if _, err := s.db.ExecContext(ctx, setServiceLimitsSQL, l.InboxTurnsPerHour, l.ReconsiderMinMs, l.ReconsiderMaxMs, l.ContinuesPerItem,
		l.ProviderDeferralMs, l.CooperatorTurnsPerHour, l.NoProgressTurns, l.AmbientTurnsPerHour, l.AnswerWindowMs, l.ClaimWaitMs,
		l.SessionBudgetTokens, l.SessionPressurePercent, sessionParticipantsColumn(l), workID); err != nil {
		return fmt.Errorf("record the limits of work %q: %w", workID, err)
	}
	return nil
}
