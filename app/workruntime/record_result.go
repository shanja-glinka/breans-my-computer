package workruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// reportOrigin is the origin of every recorded report. The runtime records the executor's answer
// whichever path delivers it, so the same report always has the same fingerprint.
const reportOrigin = threadcore.OriginSystem

// ResultRequest is the executor's report about one execution request of a work. Every report
// is recorded with the system origin, whichever path delivers it.
type ResultRequest struct {
	WorkID string
	Report workstate.ExecutionReport
}

// ResultOutcome tells what RecordResult did. Recorded is false when the report is not final
// (running, pending or unknown_request), and then the work was not touched and CommandResult is empty.
type ResultOutcome struct {
	Recorded bool
	CommandResult
}

// RecordResult turns a final report of the executor into a transition of its work. The
// command id is derived from the execution request and the status, so a repeated report is
// a receipt replay and a result is never published twice. succeeded records the result;
// failed fails the attempt as a known failure; unknown_effect fails it with an unknown
// external effect, which waits for a reconciliation and is never retried by itself;
// cancelled confirms a stop that the owner asked for, and otherwise fails the attempt as an
// unknown effect; an unknown effect of a stopping attempt keeps the item stopping for the owner and never confirms the stop;
// running, pending and unknown_request change nothing. A final report of a stopping
// item is kept as history and completes the stop in the same transaction.
type RecordResult struct {
	audience       ExchangeAudience
	runs           ProjectJournal
	deliveryChecks *ResultChecks
	store          workstate.Store
	clock          ports.Clock
	versions       AcceptanceVersions
	workspace      *Workspace
	facts          *AttemptFacts
	grace          *unknownGrace
}

// WithAttemptFacts makes the outcome of an attempt that was cut off rest on the facts of this computer (D-245): where the run could write and which
// external actions it began. It also makes an unknown outcome wait for a certain word. It needs the clock of the host. It returns uc.
func (uc *RecordResult) WithAttemptFacts(facts *AttemptFacts) *RecordResult {
	uc.facts, uc.grace = facts, newUnknownGrace(uc.clock)
	return uc
}

// AcceptanceVersions fixes the version of the tree of a work before a report is recorded, when an acceptance in it may need it
// (IMPL-072 A7.5): fixed is false only when no batch of the work with checks waits for an acceptance, and digest is empty when no
// version could be fixed. The domain compares it with the mark inside the transaction and refuses an acceptance without it.
type AcceptanceVersions interface {
	AcceptanceTree(ctx context.Context, workID, itemID string) (digest string, fixed bool)
}

// WithBatchVersions makes a report fix the version of the tree of its work first, so the acceptance of a part of a batch with checks
// is compared with the version the checks passed on (IMPL-072 A7.5); without it the version is not compared. It returns uc.
func (uc *RecordResult) WithBatchVersions(v AcceptanceVersions) *RecordResult {
	uc.versions = v
	return uc
}

// WithProjectDeliveryChecks supplies the host's read-only observer. The
// command carries no monitor credentials or operator-controlled program.
func (uc *RecordResult) WithProjectDeliveryChecks(checks *ResultChecks) *RecordResult {
	uc.deliveryChecks = checks
	return uc
}

// WithProjectWorkspace rechecks a verifier's prepared Git version before applying its terminal report.
func (uc *RecordResult) WithProjectWorkspace(workspace *Workspace) *RecordResult {
	uc.workspace = workspace
	return uc
}

// NewRecordResult wires the scenario to the store of the works.
func NewRecordResult(store workstate.Store) *RecordResult {
	return &RecordResult{store: store}
}

// WithClock gives the recorder the clock of the host. A structured report that waits needs the time to hold its
// reconsideration; without a clock such a report is an invalid action. It returns uc.
func (uc *RecordResult) WithClock(c ports.Clock) *RecordResult {
	uc.clock = c
	return uc
}

// Execute records the report of req and returns what it did. A refusal of the work comes
// back as an error that errors.Is matches, with the receipt that holds it; the store keeps the
// refusal, so repeating the report returns the same refusal. A report that cannot be prepared
// is an error without a receipt.
func (uc *RecordResult) Execute(ctx context.Context, req ResultRequest) (ResultOutcome, error) {
	return uc.execute(ctx, req, nil)
}

// execute checks the observation at the start of the transition. The store checks it again under the commit guard.
func (uc *RecordResult) execute(ctx context.Context, req ResultRequest, current func() bool) (ResultOutcome, error) {
	if req.WorkID == "" || req.Report.ExecutionRequestID == "" {
		return ResultOutcome{}, errors.New("record report: a report needs a work id and an execution request id")
	}
	local, err := isLocalAssistantAttempt(ctx, uc.store, req.WorkID, req.Report.ExecutionRequestID)
	if err != nil {
		return ResultOutcome{}, err
	}
	if local {
		return ResultOutcome{}, ErrAssistantLocalResult
	}
	if !isFinal(req.Report.Status) {
		return ResultOutcome{}, nil
	}
	ref := reportRef(req.Report)
	tree, err := uc.treeForReport(ctx, req, current)
	if err != nil {
		return ResultOutcome{}, err
	}
	req.Report.TreeDigest, req.Report.TreeFixed = tree.digest, tree.fixed
	if req.Report.Facts, err = uc.factsFor(ctx, req); err != nil {
		return ResultOutcome{}, err
	}
	var facts projectFacts
	if req.Report.Status == workstate.ExecutionSucceeded {
		ctx = projectRead(ctx, uc.store, uc.audience, req.WorkID, nowMs(uc.clock), &facts)
		if _, ok := workstate.ProjectReadFor(ctx, req.WorkID); ok && uc.runs != nil {
			if history, err := uc.runs.ReviewRuns(req.WorkID); err == nil {
				facts.runs = history
			}
		}
	}
	p, err := prepareReportWithProject(ref, req.Report, nowMs(uc.clock), tree.parts, &facts)
	if err != nil {
		return ResultOutcome{}, err
	}
	var evidence trialEvidence
	if reader, ok := uc.runs.(TrialTrees); ok && req.Report.Status == workstate.ExecutionSucceeded {
		evidence = trialTree(ctx, uc.store, req.WorkID, reader)
	}
	var res CommandResult
	if store, ok := uc.store.(workstate.SkillStore); ok {
		var rec workstate.Receipt
		var state work.State
		transition := NewSkills(uc.store).finalizeTransition(ref, req.Report, nowMs(uc.clock), p, tree, &facts)
		if current != nil || evidence.seq != 0 {
			apply := transition
			transition = func(st work.State, session workstate.SkillSession) (work.State, []work.Event, []work.Outgoing, workstate.SkillSession, json.RawMessage, error) {
				if current != nil && !current() {
					return st, nil, nil, session, nil, workstate.ErrSupersededResult
				}
				next, evs, out, saved, raw, err := apply(st, session)
				return evidence.accepted(st, next), evs, out, saved, raw, err
			}
		}
		rec, state, err = store.ApplySkillCompletion(ctx, req.WorkID, ref, p.fingerprint, req.Report.ExecutionRequestID, transition)
		res = CommandResult{Receipt: rec, State: state}
	} else {
		if current != nil {
			apply := p.transition
			p.transition = func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
				if !current() {
					return st, nil, nil, workstate.ErrSupersededResult
				}
				return apply(st)
			}
		}
		p.transition = evidence.wrap(p.transition)
		res, err = commit(ctx, uc.store, req.WorkID, ref, p)
	}
	return ResultOutcome{Recorded: true, CommandResult: res}, err
}

// factsFor collects what this computer knows of a run that ended without a result, before the transition that decides by it. The facts are no part of the
// command, so a repeated report with other facts is the same report.
func (uc *RecordResult) factsFor(ctx context.Context, req ResultRequest) (*work.Evidence, error) {
	if uc.facts == nil || req.Report.Status == workstate.ExecutionSucceeded {
		return nil, nil //nolint:nilnil // a result needs no evidence, and without the reader there is none
	}
	st, err := uc.store.Load(ctx, req.WorkID)
	if errors.Is(err, workstate.ErrUnknownWork) {
		return nil, nil //nolint:nilnil // the transition refuses the report for its own reason
	}
	if err != nil {
		return nil, err
	}
	return uc.facts.of(ctx, st, req.Report.ExecutionRequestID, runEnded(req.Report.Status))
}

func (uc *RecordResult) treeForReport(ctx context.Context, req ResultRequest, current func() bool) (acceptTree, error) {
	if req.Report.Status != workstate.ExecutionSucceeded || (uc.workspace == nil && uc.versions == nil) {
		return acceptTree{}, nil
	}
	var action workbridgev1.Action
	if reader, ok := uc.store.(workstate.SkillSessionReader); ok {
		st, session, err := reader.ReadSkillSession(ctx, req.WorkID, req.Report.ExecutionRequestID)
		if err != nil {
			return acceptTree{}, err
		}
		if st.ResultDisposition(req.Report.ExecutionRequestID) != threadcore.DispositionJudge {
			return acceptTree{}, nil
		}
		meta, err := decodeSkillMetadata(session.Data)
		if err != nil {
			return acceptTree{}, err
		}
		if meta.Native && meta.Pending != nil {
			action = meta.Pending.Action
			parts := acceptanceTrees(ctx, uc.versions, req.WorkID, action)
			if st.Project != nil && st.Project.Boxes {
				if meta.needsProjectSnapshot(action) {
					tree := uc.workspace.snapshotProjectResult(ctx, st, meta, current, nowMs(uc.clock))
					tree.parts = parts
					return tree, nil
				}
				if action.Action == workbridgev1.ActionSubmit {
					tree := uc.workspace.projectTreeForSession(ctx, st, meta, req.Report.ExecutionRequestID)
					tree.parts, tree.mergeCheck = parts, uc.workspace.mergeCheck(ctx, meta.Binding.Ref)
					if st.ProjectDeliveryReview(req.Report.ExecutionRequestID) {
						tree.deliveryReviewWatermark = st.Project.DeliveryReviewWatermark()
						if current := uc.deliveryChecks.observeProjectDelivery(ctx, st, nowMs(uc.clock), true); current != nil {
							tree.deliveryReviewBasis = &current.Basis
						}
					}
					uc.confirmProjectDelivery(ctx, st, meta, req.Report.ExecutionRequestID, &tree)
					return tree, nil
				}
			}
			return acceptTree{parts: parts}, nil
		}
	}
	action, _ = parseAction(req.Report.Result)
	return acceptTree{parts: acceptanceTrees(ctx, uc.versions, req.WorkID, action)}, nil
}

// acceptanceTrees fixes the tree of each named part before applying the action.
func acceptanceTrees(ctx context.Context, versions AcceptanceVersions, workID string, action workbridgev1.Action) map[string]work.AcceptanceTree {
	if versions == nil {
		return nil
	}
	ids := action.Accept
	if action.Action == workbridgev1.ActionAcceptPart || action.Action == workbridgev1.ActionReturnPart {
		ids = append(slices.Clone(ids), action.ItemID)
	}
	if len(ids) == 0 {
		return nil
	}
	trees := make(map[string]work.AcceptanceTree, len(ids))
	for _, id := range ids {
		digest, fixed := versions.AcceptanceTree(ctx, workID, id)
		trees[id] = work.AcceptanceTree{Digest: digest, Fixed: fixed}
	}
	return trees
}

// Re-read the pinned receipt outside the state transaction. A positive
// observation in a prepared action cannot outlive revocation, expiry, a
// changed destination or a newer failed run. An accepted group's proof
// belongs to its verifier, including while its coordinator reports it.
func (uc *RecordResult) confirmProjectDelivery(ctx context.Context, st work.State, meta skillMetadata, execution string, tree *acceptTree) {
	if st.Project.Delivery == "" {
		return
	}
	commit := tree.commit
	if check := tree.projectVersion; check != nil {
		if !check.Current {
			return
		}
		check.DeliveryUnconfirmed = true
		check.DeliveryObservedMs = nowMs(uc.clock)
		for _, attempt := range st.Attempts {
			if attempt.ID == check.ProofID && attempt.Result != nil && attempt.Result.Delivery != nil {
				execution, commit = attempt.ExecutionRequestID, attempt.Result.Delivery.Version
				break
			}
		}
	} else if !tree.fixed || meta.Pending == nil || meta.Pending.Delivery == nil {
		return
	}
	if uc.deliveryChecks == nil || commit == "" {
		return
	}
	ref := workskillv1.AttemptRef{WorkID: st.Work.ID, ExecutionRequestID: execution}
	observation := uc.deliveryChecks.RecheckProjectDelivery(ctx, ref, commit)
	if observation == nil {
		return
	}
	now := nowMs(uc.clock)
	if observation.Failed != "" {
		if check := tree.projectVersion; check != nil {
			basis, ok := st.ProjectDeliveryBasis()
			if ok && basis.Revision == check.Revision {
				check.Delivery = &work.ProjectDeliveryCheck{Basis: basis, Observation: *observation}
			}
		}
		return
	}
	proof := &observation.Proof
	if !st.Project.AcceptsDeliveryProof(proof) || !proof.Fresh(now) || proof.Version != commit {
		return
	}
	if tree.projectVersion != nil {
		tree.projectVersion.DeliveryUnconfirmed = false
		tree.projectVersion.ConfirmedDelivery = proof
	}
	tree.delivery = proof
}

// reportRef is the command reference of one final report. An unknown effect may be observed again with
// another diagnostic reason (outcome_unknown, then reconciliation_required) while the attempt stays
// uncertain; each distinct reason is its own command, so a repeated observation never reuses a receipt
// with another fingerprint, and the domain records the first one and keeps the later ones as no change.
func reportRef(rep workstate.ExecutionReport) string {
	ref := "result:" + rep.ExecutionRequestID + ":" + string(rep.Status)
	if rep.Status == workstate.ExecutionUnknownEffect {
		sum := sha256.Sum256([]byte(rep.Reason))
		ref += ":" + hex.EncodeToString(sum[:8])
	}
	return ref
}

// isFinal reports whether a report of the executor ends or changes an attempt. A running, pending or
// unknown_request report is not final: it changes nothing, so it is never recorded.
func isFinal(status workstate.ExecutionStatus) bool {
	switch status {
	case workstate.ExecutionRunning, workstate.ExecutionPending, workstate.ExecutionUnknownRequest:
		return false
	}
	return true
}

// prepareReport maps a final report to the transition that records it under the command
// reference ref.
func prepareReport(ref string, rep workstate.ExecutionReport) (prepared, error) {
	return prepareReportAt(ref, rep, 0, nil)
}

// prepareReportAt is prepareReport for a report received at nowMs milliseconds of the clock of the host; zero is no time. The
// transition of the report ends with Settle (settled), so the signals the report causes, such as a failure that repeats,
// follow it in the same transaction.
func prepareReportAt(ref string, rep workstate.ExecutionReport, nowMs int64, trees map[string]work.AcceptanceTree) (prepared, error) {
	return prepareReportWithProject(ref, rep, nowMs, trees, &projectFacts{})
}

func prepareReportWithProject(ref string, rep workstate.ExecutionReport, nowMs int64, trees map[string]work.AcceptanceTree, facts *projectFacts) (prepared, error) {
	p, err := bindReport(ref, rep, nowMs, trees, facts)
	if err != nil {
		return prepared{}, err
	}
	// The host can report a result while the bounded project stop sweep
	// has not reached this running item. Apply the stop first, so that a
	// late answer remains history and an uncertain effect stays reconcilable.
	record := p.transition
	p.transition = func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		if s.Project == nil || !s.Project.Paused && !s.Stopped() {
			return record(s)
		}
		stopped, evs, outs, err := s.StopAttemptOfStoppedWork(work.StopAttemptOfStoppedWorkInput{
			CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: rep.ExecutionRequestID,
		})
		if err != nil {
			return s, nil, nil, err
		}
		next, more, outgoing, err := record(stopped)
		if err != nil {
			return s, nil, nil, err
		}
		return next, append(evs, more...), append(outs, outgoing...), nil
	}
	return p.settle(settleEnv{ref: ref, origin: reportOrigin, nowMs: nowMs}), nil
}

// withContinuation records how the turn began (IMPL-072 A1) and the size of its context as the CLI measured it, with the output tokens of the turn
// (A2), before the transition of its result, in the same step: facts of the run that the owner, the budget of the session and the tests read. A report without them, a run without a
// session and a repeat change nothing; an outcome the work does not know is left out rather than failing the report.
func withContinuation(ref string, rep workstate.ExecutionReport, record workstate.Transition) workstate.Transition {
	if rep.Continuation == "" && rep.ContextTokens <= 0 {
		return record
	}
	return func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		noted, evs := noteRun(ref, rep, s)
		next, more, outs, err := record(noted)
		if err != nil {
			return s, nil, nil, err
		}
		return next, slices.Concat(evs, more), outs, nil
	}
}

// noteRun returns s with the facts of the run that rep carries noted on its attempt (IMPL-072 A1, A2): how the turn began and the size of its context
// with its output tokens, and the events that note them. Every completion of a succeeded run goes through it, the native completion of a participant
// that prepared its action with the Work skill as well as a plain result (live check of 17 November, defect 1). A fact the attempt cannot take, such as
// an outcome the work does not know or an attempt without a session, is left out rather than failing the report.
func noteRun(ref string, rep workstate.ExecutionReport, s work.State) (work.State, []work.Event) {
	noted, evs := s, []work.Event(nil)
	if rep.Continuation != "" {
		if n, e, _, err := noted.NoteContinuation(work.NoteContinuationInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: rep.ExecutionRequestID, Outcome: rep.Continuation}); err == nil {
			noted, evs = n, e
		}
	}
	if rep.ContextTokens > 0 {
		if n, e, _, err := noted.NoteSessionUsage(work.NoteSessionUsageInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: rep.ExecutionRequestID, ContextTokens: rep.ContextTokens, OutputTokens: rep.OutputTokens}); err == nil {
			noted, evs = n, slices.Concat(evs, e)
		}
	}
	return noted, evs
}

// bindReport maps a final report to the transition that records it, without the step that follows.
func bindReport(ref string, rep workstate.ExecutionReport, nowMs int64, trees map[string]work.AcceptanceTree, facts *projectFacts) (prepared, error) {
	id := rep.ExecutionRequestID
	stop := work.ConfirmStoppedInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id}
	var (
		op     string
		input  any
		record workstate.Transition
	)
	switch rep.Status {
	case workstate.ExecutionSucceeded:
		// The fingerprint is that of the report. The transition decides from the frozen snapshot of the attempt whether
		// the text is a plain result or the action of a run sent with the schema (actions.go).
		in := work.RecordResultInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Text: rep.Result, Evidence: rep.Evidence}
		op, input = "RecordResult", in
		record = withContinuation(ref, rep, reportTransition(ref, rep, nowMs, trees, facts))
	case workstate.ExecutionFailed:
		if limit, ok := limitAttempt(ref, rep, nowMs); ok {
			// NowMs is a clock value used by the transition to settle the hold, not part of
			// the executor's report. Keep the report fingerprint stable when a replay arrives
			// later, while still applying the time of the first receipt.
			fingerprintInput := limit
			fingerprintInput.NowMs = 0
			limit.Evidence = rep.Facts
			record := func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
				return s.LimitAttempt(limit)
			}
			return bind("LimitAttempt", fingerprintInput, "", confirmingStop(record, id, stop))
		}
		reason, _ := workbridgev1.SplitProviderLimit(rep.Reason)
		in := work.FailAttemptInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Outcome: work.OutcomeFailed, Reason: reason, Evidence: rep.Facts}
		op, input = "FailAttempt", in
		record = func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.FailAttempt(in)
		}
	case workstate.ExecutionUnknownEffect:
		in := work.FailAttemptInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Outcome: work.OutcomeUnknownEffect, Reason: rep.Reason, Evidence: rep.Facts}
		// An unknown effect never confirms a stop: on a stopping attempt the work keeps the item stopping and
		// waiting for the executor, the attempt ends as unknown_effect for the owner's reconciliation, and the
		// cancel keeps being asked until a terminal outcome confirms the stop.
		return bind("FailAttempt", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.FailAttempt(in)
		})
	case workstate.ExecutionCancelled:
		unasked := work.FailAttemptInput{CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: id, Outcome: work.OutcomeUnknownEffect, Reason: work.ReasonCancelledUnasked, Evidence: rep.Facts}
		return bind("Cancelled", stop, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			if attemptItemStopping(s, id) {
				return s.ConfirmStopped(stop)
			}
			return s.FailAttempt(unasked)
		})
	default:
		return prepared{}, fmt.Errorf("execution report of %q has unknown status %q", id, rep.Status)
	}
	return bind(op, input, "", confirmingStop(record, id, stop))
}

// limitAttempt returns the command that records a failed report whose reason is the provider limit of the login
// (workbridgev1.ReasonProviderLimit, OQ-34), and true; the reset time of the reason becomes the time of the hold of the
// work. A report without that reason, or one received without the time of the host (nowMs zero), which a hold needs,
// is no such command: it fails the attempt as every failure does.
func limitAttempt(ref string, rep workstate.ExecutionReport, nowMs int64) (work.LimitAttemptInput, bool) {
	reason, idle := workbridgev1.SplitProviderLimit(rep.Reason)
	resetAt, limited := workbridgev1.ParseProviderLimit(reason)
	if !limited || nowMs <= 0 {
		return work.LimitAttemptInput{}, false
	}
	var untilMs int64
	if !resetAt.IsZero() {
		untilMs = max(resetAt.UnixMilli(), 0) // a time before the epoch is no time either
	}
	return work.LimitAttemptInput{
		CommandRef: ref, Origin: reportOrigin, ExecutionRequestID: rep.ExecutionRequestID, Reason: reason, UntilMs: untilMs, NowMs: nowMs, Idle: idle,
	}, true
}

// confirmingStop applies record and, when the item of the attempt is stopping, confirms the stop on
// the resulting state in the same transaction. A late final report of a stopping item is thereby kept
// as history and the stop completes, so no further cancel is needed. A report the work refuses records
// nothing, and the stop still completes, because the executor has finished either way.
func confirmingStop(record workstate.Transition, executionRequestID string, stop work.ConfirmStoppedInput) workstate.Transition {
	return func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		if !attemptItemStopping(s, executionRequestID) {
			return record(s)
		}
		next, evs, outs, err := record(s)
		if err != nil {
			if !work.IsRefusal(err) {
				return s, nil, nil, err
			}
			next, evs, outs = s, nil, nil
		}
		done, confirmEvs, confirmOuts, err := next.ConfirmStopped(stop)
		if err != nil {
			return s, nil, nil, err
		}
		return done, append(evs, confirmEvs...), append(outs, confirmOuts...), nil
	}
}

// attemptItemStopping reports whether the attempt that the execution request identifies is the
// current attempt of a stopping item, which is the only case where a final report completes a stop.
// A report of an older generation stays history and never confirms the stop of a later attempt (§9).
func attemptItemStopping(s work.State, executionRequestID string) bool {
	for _, a := range s.Attempts {
		if a.ExecutionRequestID == executionRequestID {
			it, ok := s.Item(a.ItemID)
			return ok && it.State == work.ItemStopping && a.Generation == it.Generation
		}
	}
	return false
}

// recordReport feeds one report of an execution request to the recorder. A refusal that the store
// kept in a receipt is an answer, so it is not an error for the caller; a failure without a receipt
// is an error, and the request must stay unacknowledged.
func recordReport(ctx context.Context, results *RecordResult, workID string, rep workstate.ExecutionReport) error {
	_, err := applyReport(ctx, results, workID, rep, nil)
	return err
}

// applyReport also reports whether this call applied a new result to the store.
func applyReport(ctx context.Context, results *RecordResult, workID string, rep workstate.ExecutionReport, current func() bool) (applied bool, err error) {
	out, err := results.execute(ctx, ResultRequest{WorkID: workID, Report: rep}, current)
	if err == nil {
		return out.Recorded && out.Receipt.Applied && !out.Receipt.Replayed, nil
	}
	if work.IsRefusal(err) && out.Receipt.Refusal != "" {
		return false, nil
	}
	return false, err
}

// nowMs returns the time of the clock in milliseconds, or zero for a missing clock, which means no time.
func nowMs(c ports.Clock) int64 {
	if c == nil {
		return 0
	}
	return c.Now().UnixMilli()
}
