package workruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// limitsRevisionPrefix starts the configuration revision of a policy change the owner made from the site (IMPL-069).
const limitsRevisionPrefix = "limits-"

// limitsRevision is the fresh configuration revision of the site command commandID: derived from the command id, so a
// redelivered command names the same revision and replays its receipt instead of asking Core for a second revision.
func limitsRevision(commandID string) string {
	sum := sha256.Sum256([]byte(commandID))
	return limitsRevisionPrefix + hex.EncodeToString(sum[:16])
}

// configureLimits applies the owner's site command configure_limits (IMPL-069, D-121): the limits of the work's service
// policy become a policy-only registration of a fresh revision, through the same durable path as `workcore register
// --cooperator-turns-per-hour`, so Core confirms the new immutable policy and the work goes on under it. Nothing of the
// work is reset: items, counters and history stay. The command is accepted once the request is durable here; the work
// takes the new limits when Core confirmed it, and Work.limits on the site shows them then.
//
// The revision Core expected must be the work's current one. The one exception is a recovery: the current revision is a
// policy request Core refused for good, and the command names Core's authoritative predecessor instead. Any other
// difference is a concurrent change and is refused with conflict, so the owner sees it and decides again.
func (uc *SiteCommands) configureLimits(ctx context.Context, c workstate.SiteCommand, st work.State, ack workstate.CommandAck) (siteAnswer, error) {
	var a workbridgev1.ConfigureLimitsArgs
	if err := decodeSiteArgs(c.Args, &a); err != nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
	}
	if !a.Valid() {
		return siteAnswer{ack: refusedAck(ack, "invalid", invalidSite("every limit must be positive and the wait bounds in order"))}, nil
	}
	// The settings of the session of a task that the command names are within the bounds of the domain (IMPL-072, D-148); Core checked them too.
	if err := work.CheckSessionLimits(a.SessionBudgetTokens, a.SessionPressurePercent); err != nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", invalidSite("%v", err))}, nil
	}
	// The settings of single participants are in their bounds and order and name participants this work has now (IMPL-072, D-148): Core
	// judged them against the team it knows, and the computer holds the work itself. A participant the work loses later keeps its entry,
	// which the core then ignores.
	if err := checkSessionParticipants(a.SessionParticipants, st.Work.Participants); err != nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", invalidSite("%v", err))}, nil
	}
	ref := sitePrefix + c.CommandID
	revision := limitsRevision(c.CommandID)
	if st.Work.ConfigRevision != revision && st.Work.ConfigRevision != a.ExpectedRevision {
		recovery, err := uc.refusedPolicyAt(ctx, st.Work.ID, st.Work.ConfigRevision)
		if err != nil {
			return siteAnswer{}, err
		}
		if !recovery {
			return siteAnswer{ack: refusedAck(ack, "conflict", fmt.Errorf("the work moved to revision %q after the change was asked against %q", st.Work.ConfigRevision, a.ExpectedRevision))}, nil
		}
	}
	change := workstate.ServicePolicyChange(a.Change())
	res, err := NewRegisterWork(uc.store).registerPolicy(ctx, RegisterWorkRequest{
		// Only the identity of the work, so the fingerprint of the command does not follow the state of the work.
		Work:         work.Work{ID: st.Work.ID, OwnerID: st.Work.OwnerID, ConfigRevision: revision},
		CommandID:    ref,
		Origin:       threadcore.OriginHuman,
		PolicyChange: &change,
	})
	if err != nil {
		if errors.Is(err, workstate.ErrFingerprintMismatch) {
			return siteAnswer{ack: refusedAck(ack, "conflict", err)}, nil
		}
		if code, ok := workstate.RefusalCode(err); ok {
			return siteAnswer{ack: refusedAck(ack, code, err)}, nil
		}
		// A request still queued for Core, or a store that failed: the command stays leased and is applied again later.
		return siteAnswer{hold: true}, nil
	}
	if res.Receipt.Replayed {
		ack.Outcome = workstate.AckAlreadyAccepted
		return siteAnswer{ack: ack}, nil
	}
	ack.Outcome = workstate.AckAccepted
	return siteAnswer{ack: ack}, nil
}

// refusedPolicyAt reports whether revision is a policy request of the work that Core refused for good.
func (uc *SiteCommands) refusedPolicyAt(ctx context.Context, workID, revision string) (bool, error) {
	lookup, ok := uc.store.(workstate.PolicyRegistrationLookup)
	if !ok {
		return false, nil
	}
	r, found, err := lookup.PolicyRegistration(ctx, workID, revision)
	if err != nil {
		return false, fmt.Errorf("read the policy request of work %q: %w", workID, err)
	}
	return found && r.RefusalCode != "", nil
}

// checkSessionParticipants refuses settings of single participants out of their bounds or order (work.CheckSessionParticipants) or naming
// a participant the work does not have.
func checkSessionParticipants(list []workbridgev1.SessionSetting, members []work.Participant) error {
	settings := workstate.SessionSettings(list)
	if err := work.CheckSessionParticipants(settings); err != nil {
		return err
	}
	for _, s := range settings {
		if !slices.ContainsFunc(members, func(p work.Participant) bool { return p.ID == s.ParticipantID }) {
			return fmt.Errorf("%w: %q is not a participant of the work", work.ErrInvalid, s.ParticipantID)
		}
	}
	return nil
}
