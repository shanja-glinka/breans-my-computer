package workruntime

import (
	"context"
	"fmt"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ReadReady retrieves one page of the local agent's ready task identifiers.
func (uc *AgentPost) ReadReady(ctx context.Context, workID, participantID string, digest [32]byte, after int64, limit int) ([]work.Item, error) {
	if workID == "" || invalidPostingActor(participantID) || after < 0 || limit < 1 || limit > workv1.MaxAgentReadyPage+1 {
		return nil, fmt.Errorf("%w: a local ready read needs a work, an agent, a nonnegative cursor and a bounded limit", work.ErrInvalid)
	}
	return uc.store.ReadLocalReady(ctx, workID, participantID, digest, after, limit)
}

// LocalExecutionRequest identifies one operation of the local native executor.
type LocalExecutionRequest struct {
	WorkID             string
	ParticipantID      string
	CommandID          string
	Credential         [32]byte
	Op                 string
	ItemID             string
	ExpectedRevision   int64
	ExecutionRequestID string
	Text               string
	Evidence           []string
	Outcome            string
	Verdict            string
	Remarks            string
	Reason             string
}

// LocalExecutionResult contains the command receipt and an optional authorized
// view of the claimed attempt.
type LocalExecutionResult struct {
	Receipt workstate.Receipt
	Claim   *work.LocalClaimView
}

// ExecuteLocal applies an explicitly granted native claim or attempt report.
// The work does not enqueue a managed execution request.
func (uc *AgentPost) ExecuteLocal(ctx context.Context, req LocalExecutionRequest) (LocalExecutionResult, error) {
	if req.WorkID == "" || invalidPostingActor(req.ParticipantID) || req.CommandID == "" {
		return LocalExecutionResult{}, fmt.Errorf("%w: a local execution action needs a Work, an agent and a command id", work.ErrInvalid)
	}
	var executionID string
	receipt, state, err := uc.store.ApplyAgentPost(ctx, req.WorkID, req.ParticipantID, req.Credential, func(grant workstate.AgentPostGrant) (string, string, workstate.Transition, error) {
		if !grant.ExecuteOwnTasks {
			return "", "", nil, workstate.ErrAgentPostUnauthorized
		}
		ref := postingID("local-execution-", grant.ParticipantID, grant.AgentID, req.CommandID)
		p, id, err := prepareLocalExecution(ref, grant.ParticipantID, req, nowMs(uc.clock))
		executionID = id
		return ref, p.fingerprint, p.transition, err
	})
	res := LocalExecutionResult{Receipt: receipt}
	if res.Receipt.CommandID != "" {
		res.Receipt.CommandID = req.CommandID
	}
	if err == nil && req.Op == workv1.OpAgentClaim {
		if view, ok := state.LocalClaim(req.ParticipantID, executionID); ok {
			res.Claim = &view
		}
	}
	return res, err
}

func prepareLocalExecution(ref, actor string, req LocalExecutionRequest, currentTime int64) (prepared, string, error) {
	origin := threadcore.OriginAgent
	switch req.Op {
	case workv1.OpAgentClaim:
		if req.ItemID == "" || req.ExpectedRevision < 1 {
			return prepared{}, "", fmt.Errorf("%w: a claim needs a task and revision", work.ErrInvalid)
		}
		in := work.LocalClaimInput{
			CommandRef: ref, ActorID: actor, ItemID: req.ItemID, ExpectedRevision: req.ExpectedRevision,
			Attempt: work.AttemptSlot{AttemptID: postingID("local-attempt-", ref), ExecutionRequestID: postingID("local-exec-", ref)},
		}
		p, err := bind("LocalClaim", in, req.ItemID, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
			run := in
			run.NowMs = currentTime
			return st.ClaimLocal(run)
		})
		return p, in.Attempt.ExecutionRequestID, err
	case workv1.OpAgentSubmit:
		if req.ExecutionRequestID == "" || strings.TrimSpace(req.Text) == "" {
			return prepared{}, "", fmt.Errorf("%w: a local result needs a claim and text", work.ErrInvalid)
		}
		in := work.RecordResultInput{
			CommandRef: ref, Origin: origin, ExecutionRequestID: req.ExecutionRequestID,
			Text: req.Text, Evidence: req.Evidence, ReviewItemID: postingID("local-review-", ref),
		}
		p, err := bind("SubmitLocal", in, "", func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return st.SubmitLocal(actor, in)
		})
		return p, "", err
	case workv1.OpAgentReview:
		in := work.ReviewVerdictInput{
			CommandRef: ref, Origin: origin, ExecutionRequestID: req.ExecutionRequestID,
			Verdict: req.Verdict, Remarks: req.Remarks, FixItemID: postingID("local-fix-", ref),
		}
		p, err := bind("ReviewLocal", in, "", func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return st.ReviewLocal(actor, in)
		})
		return p, "", err
	case workv1.OpAgentEnd:
		stopped := req.Outcome == "stopped"
		outcome := work.AttemptOutcome(req.Outcome)
		if req.ExecutionRequestID == "" || (!stopped && outcome != work.OutcomeFailed && outcome != work.OutcomeUnknownEffect) {
			return prepared{}, "", fmt.Errorf("%w: report failed, unknown_effect or stopped for a local claim", work.ErrInvalid)
		}
		in := work.FailAttemptInput{CommandRef: ref, Origin: origin, ExecutionRequestID: req.ExecutionRequestID, Outcome: outcome, Reason: req.Reason}
		p, err := bind("EndLocal", in, "", func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return st.EndLocal(actor, in, stopped)
		})
		return p, "", err
	default:
		return prepared{}, "", ErrUnsupportedOp
	}
}
