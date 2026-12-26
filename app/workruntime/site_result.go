package workruntime

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// WithResults gives the commands of the site the result of a work (D-224 item 6). It returns uc.
func (uc *SiteCommands) WithResults(r *WorkResults) *SiteCommands {
	uc.results = r
	var trees TrialTrees
	if r != nil {
		trees = r.shots
	}
	uc.command.WithTrialTrees(trees)
	return uc
}

// resultCommand runs a press of the owner on the result of a work. This is the one way to it: no action of an agent and no command of the terminal
// leads here. A refusal carries the word of the reason; the files it speaks of are in the record of the result.
func (uc *SiteCommands) resultCommand(ctx context.Context, c workstate.SiteCommand, ack workstate.CommandAck) (siteAnswer, error) {
	if uc.results == nil {
		return siteAnswer{ack: refusedAck(ack, codeResourcesUnavailable, errors.New("this computer keeps no results of works"))}, nil
	}
	var (
		word    string
		already bool
		err     error
	)
	if c.Op == workbridgev1.OpOpenResult {
		var a workbridgev1.OpenResultArgs
		if err := decodeSiteArgs(c.Args, &a); err != nil {
			return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
		}
		if a.Target != workbridgev1.OpenResultFolder && a.Target != workbridgev1.OpenResultPage {
			return siteAnswer{ack: refusedAck(ack, "invalid", invalidSite("unknown target of an open"))}, nil
		}
		word, err = uc.results.Open(ctx, c.WorkID, c.CommandID, a.Target)
	} else {
		var a workbridgev1.ResultArgs
		if err := decodeSiteArgs(c.Args, &a); err != nil {
			return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
		}
		if !a.Valid() {
			return siteAnswer{ack: refusedAck(ack, "invalid", invalidSite("a result needs its version"))}, nil
		}
		if c.Op == workbridgev1.OpApplyResult {
			word, already, err = uc.results.Apply(ctx, c.WorkID, a.Version)
		} else {
			word, already, err = uc.results.Return(ctx, c.WorkID, a.Version)
		}
	}
	switch {
	case err != nil:
		return siteAnswer{}, err
	case word != "":
		return siteAnswer{ack: refusedAck(ack, word, errors.New(word))}, nil
	}
	ack.Outcome = workstate.AckAccepted
	if already {
		ack.Outcome = workstate.AckAlreadyAccepted
	}
	return siteAnswer{ack: ack}, nil
}
