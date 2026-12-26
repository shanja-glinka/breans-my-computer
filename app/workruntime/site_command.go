package workruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// sitePrefix is the prefix of the command reference of a site command, so a site command id never collides with a
// CLI command id.
const sitePrefix = "site:"

// siteAnswer is the result of one leased command: the acknowledgement it earns, the remote failure that keeps the
// command leased, or hold, which leaves the command leased without an acknowledgement (design Assignment).
type siteAnswer struct {
	ack    workstate.CommandAck
	remote error
	hold   bool
}

// SiteOutcome counts what one pass over the leased site commands did. Remote is the first failure of Core in the pass:
// the commands it left unacknowledged are leased again by Core.
type SiteOutcome struct {
	Acknowledged int
	Remote       error
}

// SiteCommands applies the site commands that Core leases to this host and acknowledges each one (IMPL-067 B3b, F5, F6).
// A command runs through the same Command path as the CLI, with the command reference "site:"+command id, the owner of
// the work as its actor (the human author for a delegated message, D-114) and the human origin, so a redelivered command is a receipt replay of the core (B2). The
// operation rebind registers the work for this host and writes no domain transition. A due duty has the system origin
// and is addressed to the Work's duty slot.
type SiteCommands struct {
	audience ExchangeAudience
	store    workstate.Store
	mover    *rebindMove
	command  *Command
	proj     workstate.Projector
	// team registers a work again with another assembly revision (OpApplyTeam); nil on a computer that cannot.
	team *RegisterAssembly
	// resources takes the copy of a project away and makes it again (OpReleaseBox and the others of the resource); nil on a computer that cannot.
	resources *BoxResources
	// results transfers, returns and opens the result of a work; nil on a computer that cannot.
	results *WorkResults
	// assistant is the ordered intake of the local assistant (IMPL-083 phase 4); nil leaves the commands with a WorkInput as they were.
	assistant *AssistantIntake
	// route takes each accepted owner message of the local assistant to its representative turn; nil routes nothing.
	route AssistantRoute
	// routeLog reports a failed route and a failed intake of a typed command; nil uses the default logger.
	routeLog *slog.Logger
}

// NewSiteCommands wires the scenario to the store, its journal and the link to Core.
func NewSiteCommands(store workstate.Store, journal workstate.Journal, proj workstate.Projector) *SiteCommands {
	return &SiteCommands{store: store, mover: &rebindMove{store: store, journal: journal, proj: proj}, command: NewCommand(store), proj: proj}
}

// WithTeam gives the commands of the site the registration of an assembly revision, which OpApplyTeam needs. It returns uc.
func (uc *SiteCommands) WithTeam(r *RegisterAssembly) *SiteCommands {
	uc.team = r
	return uc
}

// WithAssistantIntake gives the commands of the site the ordered intake of the local assistant (IMPL-083 phase 4): a command with a
// WorkInput and a gap tombstone go through it. Without it they are applied as before. It returns uc.
func (uc *SiteCommands) WithAssistantIntake(i *AssistantIntake) *SiteCommands {
	uc.assistant = i
	return uc
}

// WithClock gives the commands of the site the clock of the host (see Command.WithClock). It returns uc.
func (uc *SiteCommands) WithClock(c ports.Clock) *SiteCommands {
	uc.command.WithClock(c)
	return uc
}

// WithAttemptFacts gives the word of the owner about an interrupted attempt the proof of the end of its run (see Command.WithAttemptFacts). It returns uc.
func (uc *SiteCommands) WithAttemptFacts(facts *AttemptFacts) *SiteCommands {
	uc.command.WithAttemptFacts(facts)
	return uc
}

// Execute polls up to limit leased commands and applies them in the order Core returned them. A command whose
// acknowledgement or remote call fails stays leased, and the first such failure is returned in the outcome. An error
// of the local store stops the pass and is returned.
func (uc *SiteCommands) Execute(ctx context.Context, limit int) (SiteOutcome, error) {
	cmds, err := uc.proj.PollCommands(ctx, limit)
	if err != nil {
		return SiteOutcome{Remote: err}, nil
	}
	var out SiteOutcome
	for _, c := range cmds {
		ans, err := uc.apply(ctx, c)
		if err != nil {
			return out, err
		}
		if ans.hold {
			continue
		}
		if ans.remote == nil {
			ans.remote = uc.proj.AckCommand(ctx, ans.ack)
		}
		if ans.remote != nil {
			if out.Remote == nil {
				out.Remote = ans.remote
			}
			continue
		}
		out.Acknowledged++
	}
	return out, nil
}

// apply runs one leased command and returns the acknowledgement it earns. A remote failure keeps the command leased,
// such as a failed registration of a rebind; an error returned here is a failure of the local store.
func (uc *SiteCommands) apply(ctx context.Context, c workstate.SiteCommand) (siteAnswer, error) {
	ack := workstate.CommandAck{CommandID: c.CommandID, WorkID: c.WorkID}
	if err := checkSiteCommand(c); err != nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
	}
	st, err := uc.store.Load(ctx, c.WorkID)
	if errors.Is(err, workstate.ErrUnknownWork) {
		// A work this computer does not know may still be registered in a moment, so the first deliveries are held
		// unacknowledged, and Core leases the command again. Only the last one refuses it.
		if c.DeliveryCount < workbridgev1.UnknownWorkDeliveries {
			return siteAnswer{hold: true}, nil
		}
		return siteAnswer{ack: refusedAck(ack, codeWorkNotRegistered, fmt.Errorf("work %q is not registered on this computer", c.WorkID))}, nil
	}
	if err != nil {
		return siteAnswer{}, fmt.Errorf("load work %q for site command: %w", c.WorkID, err)
	}
	if c.PublicationRejection != nil || c.Op == workbridgev1.WorkPublicationRejectedOp {
		return uc.applyPublicationRejection(ctx, c, ack)
	}
	if c.PublicationVisible != nil || c.Op == workbridgev1.WorkPublicationVisibleOp {
		return uc.applyPublicationVisible(ctx, c, ack)
	}
	if (c.WorkInput != nil || c.Op == workbridgev1.WorkInputGapOp) && uc.assistant != nil {
		return uc.applyAssistantInput(ctx, c, ack)
	}
	if c.Op == workbridgev1.OpDueDuty {
		return uc.applyDueDuty(ctx, c, ack)
	}
	if c.Op == workbridgev1.OpNativeDelegate {
		return uc.applyNativeDelegate(ctx, c, ack)
	}
	if c.Op == workbridgev1.OpComputerAnswer {
		return uc.applyComputerAnswer(ctx, c, ack)
	}
	if workbridgev1.IsResourceOp(c.Op) {
		return uc.resourceCommand(ctx, c, st, ack)
	}
	if workbridgev1.IsResultOp(c.Op) {
		return uc.resultCommand(ctx, c, ack)
	}
	if c.Op == workbridgev1.OpConfigureLimits {
		return uc.configureLimits(ctx, c, st, ack)
	}
	if c.Op == workbridgev1.OpApplyTeam {
		return uc.applyTeam(ctx, c, st, ack)
	}
	ref := sitePrefix + c.CommandID
	in, err := siteInput(c.Op, ref, c.Args)
	if err != nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
	}
	actor, err := siteActor(st.Work, in)
	if err != nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
	}
	switch in.(type) {
	case workbridgev1.ProjectConditionArgs, work.AcceptResultInput:
		return uc.projectCommand(ctx, c, ack, actor, ref, in)
	}
	if message, ok := in.(work.AcceptMessageInput); ok && actor == st.Work.OwnerID {
		// Only the registered Messenger ingress may reserve this prefix. An explicit
		// question, quote, or addressee keeps the delivery chosen by the author.
		id, fromChat := strings.CutPrefix(c.CommandID, workconvv1.CommandIDPrefixMessage)
		if fromChat && id != "" {
			if err := linkReplyResult(ctx, uc.store, c.WorkID, &message); err != nil {
				return siteAnswer{}, err
			}
		}
		message.CoordinateOwnerFollowup = fromChat && id != "" && strings.TrimSpace(message.Text) != "" &&
			message.AddressedTo == "" && message.ReplyToQuestionID == "" && message.Reply == nil
		in = message
	}
	res, err := uc.command.Execute(ctx, CommandRequest{
		WorkID:    c.WorkID,
		CommandID: ref,
		Actor:     actor,
		Origin:    threadcore.OriginHuman,
		Op:        in,
		fromSite:  true,
	})
	return ackSiteResult(ack, res, err)
}

// applyDueDuty uses the same durable system ingress as local duty. The server command lease establishes
// deadline eligibility and the site reference lets Core settle the command from the projected event.
func (uc *SiteCommands) applyDueDuty(ctx context.Context, c workstate.SiteCommand, ack workstate.CommandAck) (siteAnswer, error) {
	var args workbridgev1.DueDutyArgs
	if err := decodeSiteArgs(c.Args, &args); err != nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
	}
	if args.DueAt.IsZero() {
		return siteAnswer{ack: refusedAck(ack, "invalid", invalidSite("scheduled duty needs a deadline"))}, nil
	}
	ref := sitePrefix + c.CommandID
	p, err := dutyMessage(c.WorkID, ref, args.Text, args.DueAt, args.Target)
	if err != nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
	}
	if args.Target != nil {
		// The receipt is looked up before this transition, so an already applied duty can acknowledge a late replay.
		apply := p.transition
		p.transition = func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			if uc.command.clock == nil || !args.DueAt.Before(c.NativeNotAfter) || !uc.command.clock.Now().Before(c.NativeNotAfter) {
				return s, nil, nil, invalidSite("native Work duty grant deadline is missing or ended")
			}
			return apply(s)
		}
	}
	res, err := commit(ctx, uc.store, c.WorkID, ref, p.settle(settleEnv{ref: ref, origin: threadcore.OriginSystem}))
	return ackSiteResult(ack, res, err)
}

func ackSiteResult(ack workstate.CommandAck, res CommandResult, err error) (siteAnswer, error) {
	if err != nil {
		if errors.Is(err, workstate.ErrFingerprintMismatch) {
			return siteAnswer{ack: refusedAck(ack, "conflict", err)}, nil
		}
		code, ok := workstate.RefusalCode(err)
		if !ok {
			return siteAnswer{}, err
		}
		return siteAnswer{ack: refusedAck(ack, code, err)}, nil
	}
	if res.Receipt.Replayed {
		ack.Outcome = workstate.AckAlreadyAccepted
		return siteAnswer{ack: ack}, nil
	}
	ack.Outcome = workstate.AckAccepted
	return siteAnswer{ack: ack}, nil
}

// codeWorkNotRegistered is the refusal code of a command for a work the computer does not know.
const codeWorkNotRegistered = "work_not_registered"

// noopTransition is the transition of a command that changes no state; the store keeps only its receipt.
func noopTransition(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
	return s, nil, nil, nil
}

// checkSiteCommand refuses a leased command whose ids do not fit the contract before the store is read.
func checkSiteCommand(c workstate.SiteCommand) error {
	if c.CommandID == "" || len(c.CommandID) > workbridgev1.MaxCommandIDBytes {
		return fmt.Errorf("command id must be 1 to %d bytes", workbridgev1.MaxCommandIDBytes)
	}
	if c.WorkID == "" || len(c.WorkID) > workbridgev1.MaxIDBytes {
		return fmt.Errorf("work id must be 1 to %d bytes", workbridgev1.MaxIDBytes)
	}
	return nil
}

// refusedAck returns ack as a refusal with code and a reason bounded to workbridgev1.MaxReasonBytes.
func refusedAck(ack workstate.CommandAck, code string, cause error) workstate.CommandAck {
	ack.Outcome = workstate.AckRefused
	ack.Code = code
	ack.Reason = boundedReason(cause.Error())
	return ack
}

// boundedReason returns text cut to at most workbridgev1.MaxReasonBytes bytes at a rune boundary.
func boundedReason(text string) string {
	if len(text) <= workbridgev1.MaxReasonBytes {
		return text
	}
	cut := workbridgev1.MaxReasonBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}
