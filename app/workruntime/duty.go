package workruntime

import (
	"context"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// DutyAuthorID is the reserved author of the messages that duty events become (IMPL-067 B4 N7). The domain does not
// reserve it, so the runtime refuses it as the id of an owner, a representative or a participant of a registration
// and as the actor of an ordinary command: only [Duty] writes a message under it.
const DutyAuthorID = "system:duty"

// dutyCommandPrefix starts the command id of every duty event, so one event id is one command and a repeat is a
// receipt replay, also after a restart (B2).
const dutyCommandPrefix = workstate.TimerDutyCommandPrefix

// ErrNoDuty reports a work in which no participant holds a role marked for duty, so a duty event has no slot to go to.
var ErrNoDuty = fmt.Errorf("%w: the work has no participant with a duty role", work.ErrInvalid)

// ErrReservedID reports a registration or a command that names the reserved author of duty events.
var ErrReservedID = fmt.Errorf("%w: the id %q is reserved for duty events", work.ErrInvalid, DutyAuthorID)

// DutyRequest is one duty event of a work: EventID names the event once, so the same event sent again is the same
// command, and Text is what the duty slot is asked to do.
type DutyRequest struct {
	WorkID  string
	EventID string
	Text    string
}

// Duty accepts a duty event as a message of the system origin, addressed to the duty slot of the work: the first
// participant, in the order of the work, that holds a role marked for duty, in that role. Its command id derives from
// the event id and its message and item ids derive from the command id (workids), so a repeat of the event never
// creates a second item, whether it arrives again at once or after a restart.
type Duty struct {
	store workstate.Store
}

// NewDuty wires the scenario to the store of the works.
func NewDuty(store workstate.Store) *Duty {
	return &Duty{store: store}
}

// Execute accepts the event and returns the result of the command. A work without a duty slot is refused with
// ErrNoDuty before anything is written.
func (uc *Duty) Execute(ctx context.Context, req DutyRequest) (CommandResult, error) {
	cmdID, p, err := prepareDuty(req)
	if err != nil {
		return CommandResult{}, err
	}
	st, err := uc.store.Load(ctx, req.WorkID)
	if err != nil {
		return CommandResult{}, fmt.Errorf("load work %q: %w", req.WorkID, err)
	}
	if _, _, ok := st.DutyTarget(); !ok {
		return CommandResult{}, ErrNoDuty
	}
	return commit(ctx, uc.store, req.WorkID, cmdID, p.settle(settleEnv{ref: cmdID, origin: threadcore.OriginSystem}))
}

func prepareDuty(req DutyRequest) (string, prepared, error) {
	cmdID := dutyCommandPrefix + req.EventID
	if req.EventID == "" || len(cmdID) > workv1.MaxIDBytes || !utf8.ValidString(req.EventID) {
		return "", prepared{}, fmt.Errorf("%w: a duty event needs an id of at most %d bytes", work.ErrInvalid, workv1.MaxIDBytes-len(dutyCommandPrefix))
	}
	p, err := dutyMessage(req.WorkID, cmdID, req.Text, time.Time{}, nil)
	return cmdID, p, err
}

func dutyMessage(workID, cmdID, text string, scheduledAt time.Time, target *workbridgev1.DueDutyTarget) (prepared, error) {
	if err := checkIDs(workID, cmdID); err != nil {
		return prepared{}, err
	}
	if text == "" || len(text) > work.MaxTextBytes {
		return prepared{}, fmt.Errorf("%w: a duty event needs a text of at most %d bytes", work.ErrInvalid, work.MaxTextBytes)
	}
	in := work.AcceptMessageInput{
		CommandRef: cmdID, Origin: threadcore.OriginSystem, AuthorID: DutyAuthorID,
		ItemID: workids.ItemID(cmdID), MessageID: workids.MessageID(cmdID), Text: text,
	}
	apply := func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		if !scheduledAt.IsZero() && s.Work.LocalOnly {
			return s, nil, nil, invalidSite("scheduled duty requires a managed Work")
		}
		cmd := in
		if target != nil {
			if !target.Valid() || !hasScheduledParticipant(s.Work, *target) {
				return s, nil, nil, invalidSite("scheduled participant or Work revision changed")
			}
			cmd.AddressedTo = target.ParticipantID
		} else {
			to, role, ok := s.DutyTarget()
			if !ok {
				return s, nil, nil, ErrNoDuty
			}
			cmd.AddressedTo, cmd.Role = to, role
		}
		if !scheduledAt.IsZero() && target == nil {
			return s.AcceptScheduledOwnerInput(cmd)
		}
		return s.AcceptMessage(cmd)
	}
	if scheduledAt.IsZero() {
		return bind("Duty", in, "", apply)
	}
	return bind("ScheduledDuty", struct {
		Message work.AcceptMessageInput
		DueAt   time.Time
		Target  *workbridgev1.DueDutyTarget `json:",omitempty"`
	}{in, scheduledAt.UTC(), target}, "", apply)
}

func hasScheduledParticipant(w work.Work, target workbridgev1.DueDutyTarget) bool {
	return w.ConfigRevision == target.Revision && slices.ContainsFunc(w.Participants, func(p work.Participant) bool {
		return p.ID == target.ParticipantID && p.AgentID == target.AgentID && (p.Kind == "" || p.Kind == work.ParticipantMember)
	})
}

// refuseReserved returns ErrReservedID when any of the ids is the reserved author of duty events.
func refuseReserved(ids ...string) error {
	if slices.Contains(ids, DutyAuthorID) {
		return ErrReservedID
	}
	if slices.Contains(ids, work.ComputerAuthorID) {
		return fmt.Errorf("%w: the id %q is reserved for the agent of the computer", work.ErrInvalid, work.ComputerAuthorID)
	}
	return nil
}
