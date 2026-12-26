package workruntime

import (
	"context"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// personalWorks requires a current answer for each Work of the signing host's owner.
func personalWorks(ctx context.Context, audience ExchangeAudience, ids ...string) bool {
	if audience == nil || len(ids) == 0 {
		return false
	}
	answers, err := audience.ExchangeAudience(ctx, ids...)
	return err == nil && slices.EqualFunc(answers, ids, func(answer workbridgev1.ExchangeAudience, id string) bool {
		return answer.WorkID == id && answer.Outcome == workbridgev1.ExchangeAudienceAllowed && answer.Version > 0
	})
}

type projectFacts struct {
	memory work.ProjectMemoryInput
	runs   []work.RunFact
}

// projectRead asks about the audience before entering the write transaction. The store supplies the conditions only inside it.
func projectRead(ctx context.Context, store any, audience ExchangeAudience, id string, now int64, facts *projectFacts) context.Context {
	peer, ok := store.(interface {
		ProjectMemoryEnabled(context.Context, string) bool
	})
	if !ok || !peer.ProjectMemoryEnabled(ctx, id) || !personalWorks(ctx, audience, id) {
		return ctx
	}
	return workstate.WithProjectRead(ctx, workstate.ProjectRead{WorkID: id, NowMs: now, Receive: func(m work.ProjectMemoryInput) { facts.memory = m }})
}

// WithProjectAudience gives site commands the current audience of the Work.
func (uc *SiteCommands) WithProjectAudience(a ExchangeAudience) *SiteCommands {
	uc.audience = a
	return uc
}

// WithProjectAudience gives scheduling the current audience of the Work.
func (uc *Schedule) WithProjectAudience(a ExchangeAudience) *Schedule { uc.audience = a; return uc }

// WithProjectJournal gives a terminal report the current audience and the computer's own run records.
func (uc *RecordResult) WithProjectJournal(a ExchangeAudience, runs ProjectJournal) *RecordResult {
	uc.audience = a
	uc.runs = runs
	return uc
}

// projectCommand binds the owner's action to a receipt without including the live journal in its fingerprint.
func (uc *SiteCommands) projectCommand(ctx context.Context, c workstate.SiteCommand, ack workstate.CommandAck, actor, ref string, op any) (siteAnswer, error) {
	var facts projectFacts
	now := nowMs(uc.command.clock)
	ctx = projectRead(ctx, uc.store, uc.audience, c.WorkID, now, &facts)
	if accept, ok := op.(work.AcceptResultInput); ok {
		p, err := bindOp(accept, ref, actor, threadcore.OriginHuman, actor, now)
		if err != nil {
			return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
		}
		p.transition = func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
			accept.CommandRef, accept.Origin, accept.ActorID, accept.ProjectMemory = ref, threadcore.OriginHuman, actor, facts.memory
			return st.AcceptResult(accept)
		}
		if uc.results != nil {
			p.transition = trialTree(ctx, uc.store, c.WorkID, uc.results.shots).wrap(p.transition)
		}
		res, err := commit(ctx, uc.store, c.WorkID, ref, p.settle(settleEnv{ref: ref, origin: threadcore.OriginHuman, nowMs: now}))
		return ackSiteResult(ack, res, err)
	}
	p, err := bind(c.Op, op, "", func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		args := op.(workbridgev1.ProjectConditionArgs)
		cmd := work.ProjectConditionInput{CommandRef: ref, Origin: threadcore.OriginHuman, ActorID: actor, Key: args.Key, ProjectMemory: facts.memory}
		if args.Action == workbridgev1.ProjectConditionDrop {
			return st.DropProjectCondition(cmd)
		}
		return st.RestoreProjectCondition(cmd)
	})
	if err != nil {
		return siteAnswer{}, err
	}
	res, err := commit(ctx, uc.store, c.WorkID, ref, p.settle(settleEnv{ref: ref, origin: threadcore.OriginHuman, nowMs: now}))
	return ackSiteResult(ack, res, err)
}

// linkReplyResult resolves only the direct live reply. The kernel checks the corresponding submitted attempt.
func linkReplyResult(ctx context.Context, store any, id string, in *work.AcceptMessageInput) error {
	if in.Reply == nil || len(in.Reply.Entries) == 0 || in.Reply.Entries[0].State != workbridgev1.ReplyStateLive {
		return nil
	}
	journal, ok := store.(interface {
		ReplyResultTextID(context.Context, string, string) (string, error)
	})
	if !ok {
		return nil
	}
	text, err := journal.ReplyResultTextID(ctx, id, in.Reply.Entries[0].ID)
	if err == nil {
		in.ReplyResultTextID = text
	}
	return err
}
