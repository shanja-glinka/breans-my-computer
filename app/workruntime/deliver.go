package workruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// deliverBatch is the number of outbox requests read at a time to start with.
const deliverBatch = 64

// DeliveryFailure is an outbox request that a pass left unacknowledged, because its executor
// call, its answer, or the recording of its report failed. Err holds the reason as text.
type DeliveryFailure struct {
	WorkID             string
	ExecutionRequestID string
	Err                string
}

// DeliverResult counts the outbox requests that a pass acknowledged and lists the requests it
// left unacknowledged, in outbox order.
type DeliverResult struct {
	Acked  int
	Failed []DeliveryFailure
}

// Deliver is one pass over the undelivered requests of the outbox, oldest first. Each request
// is handed to the executor, with its work, and acknowledged when the executor accepts it and its
// report is recorded. A register request hands the work to the registrar instead, and is acknowledged
// when the registrar confirms it.
// The order that matters is the order of one attempt: its execute request and its cancel (the chain of one execution
// request id), and the register request of the work against everything behind it. A failure of one request therefore
// holds back the chain of that request for the rest of the pass, and the requests of the other attempts of the work,
// which do not depend on it, go on (IMPL-067 F-006): an execute request the executor has not accepted or holds, a cancel
// or a stop probe it has not confirmed, an answer that is lost or names another request. Such a failure also keeps the
// register request of the work, and, as nothing behind a register request that is not confirmed may start, every request
// of the work behind it; a register request is never overtaken. The one exception is an execute request that the
// executor holds for a missing capability of the computer (capability_missing:<name>), of an attempt that records its
// hold: it lets a register request pass, so the owner can register the work again (a new revision, a rebind) while the
// run waits; the held request is sent again with the snapshot frozen with its attempt, whatever revision the work has by
// then. A failed register request, a failed read or write of the store (loading the work, recording a report or a
// hold), a malformed request, and the answer that the limits of the provider are used up (the whole work holds, K125),
// hold back every later request of the work.
// The failed request stays unacknowledged, and the next pass submits the same execution request
// again; the executor answers that idempotently. A report the work refuses is still acknowledged,
// because the refusal is stored and answers the same way every time.
//
// An execute request of an attempt whose stop was requested is never started, whether the executor has answered
// it as not accepted, lost its answer, or never seen it. Its cancel is sent to the executor for the same execution
// request instead (a probe, see probeStopped). The executor keeps a cancel mark for a request it has not seen, and
// answers a later submit of that id as cancelled, so the probe is safe without any memory of this process.
type Deliver struct {
	store          workstate.Store
	outbox         workstate.Outbox
	registrar      workstate.Registrar
	executor       workstate.Executor
	results        *RecordResult
	notes          *Notes
	clock          ports.Clock
	gate           FolderGate
	audience       ExchangeAudience
	stage          func(context.Context, TurnStage)
	deliveryChecks *ResultChecks
	interrupted    *Interrupted
}

// WithInterrupted keeps an attempt that writes from starting while the previous run may still be alive in its copy (D-245). It returns uc.
func (uc *Deliver) WithInterrupted(i *Interrupted) *Deliver {
	uc.interrupted = i
	return uc
}

// ExchangeAudience asks Core whether the exchange between works may pass for the works it names, now (work:exchange-audience, IMPL-072 A8,
// D-148 item 9, the owner's decision of 16.11): only between personal works of one owner, with no other person in their conversations. The
// answer names every work asked, in its order. A *workstate.RefusedError is a final refusal of the question; any other error is no answer.
type ExchangeAudience interface {
	ExchangeAudience(ctx context.Context, workIDs ...string) ([]workbridgev1.ExchangeAudience, error)
}

// exchangeRecorder is the part of a store that records the latest answer of Core about the exchange of a work: it turns the exchange of the work
// on (allowed) or off (anything else). Only that answer changes it.
type exchangeRecorder interface {
	SetExchange(ctx context.Context, workID string, allowed bool) error
}

// WithExchangeAudience makes the delivery ask Core before an exchange between works passes, and after a work is registered, and record its
// answer for each work. Without it no exchange is delivered (access_unconfirmed) and no work takes one. It returns uc.
func (uc *Deliver) WithExchangeAudience(a ExchangeAudience) *Deliver {
	uc.audience = a
	return uc
}

// NewDeliver wires the scenario to the store, which loads the work of a register request, to the
// outbox, to the registrar, to the executor and to the result recorder.
func NewDeliver(store workstate.Store, outbox workstate.Outbox, registrar workstate.Registrar, executor workstate.Executor, results *RecordResult) *Deliver {
	return &Deliver{store: store, outbox: outbox, registrar: registrar, executor: executor, results: results}
}

// WithProjectDeliveryChecks rechecks the pinned monitor before dispatching an automated project review.
func (uc *Deliver) WithProjectDeliveryChecks(checks *ResultChecks) *Deliver {
	uc.deliveryChecks = checks
	return uc
}

// TurnStage is one stage of an execute request in the work core, reported to the observer set by WithStage: its surface and route,
// the stage code and its attributes. The core does not know when the person's message was accepted, so no time is reported.
type TurnStage struct {
	Surface string
	Route   string
	Stage   string
	// Attrs are the stage's own bounded attributes, ids and codes, written after the fields above.
	Attrs []slog.Attr
}

// WithStage makes the delivery report the delivered stage of the execute requests to f: once for each request that the executor
// answers without holding it, after the report is recorded and the outbox acknowledges it for the first time. It returns uc.
func (uc *Deliver) WithStage(f func(context.Context, TurnStage)) *Deliver {
	uc.stage = f
	return uc
}

// noteStage reports one stage of an execute request to the observer, if one is set.
func (uc *Deliver) noteStage(ctx context.Context, stage string, attrs ...slog.Attr) {
	if uc.stage != nil {
		uc.stage(ctx, TurnStage{Surface: "work", Route: "work", Stage: stage, Attrs: attrs})
	}
}

// WithNotes makes the delivery note why the executor holds an execute request (a missing capability of the computer),
// and forget the note when the executor accepts it. It returns uc.
func (uc *Deliver) WithNotes(n *Notes) *Deliver {
	uc.notes = n
	return uc
}

// WithGate gives the delivery the gate of the folder: an execute request of a work whose folder is not admitted (D-143) is left in the outbox
// and handed to the executor when it is. It returns uc.
func (uc *Deliver) WithGate(g FolderGate) *Deliver {
	uc.gate = g
	return uc
}

// WithClock gives the delivery the clock of the host: the answer of Core that the limits of the provider are used up
// (limits_exhausted:<t>) then holds the whole work until t, from the time of its command (K125). Without a clock the answer
// is not recorded and the request waits as before. It returns uc.
func (uc *Deliver) WithClock(c ports.Clock) *Deliver {
	uc.clock = c
	return uc
}

// Execute runs one pass and returns what it acknowledged and what it left. It returns an error
// only for a failure of the outbox itself: a failed read, a failed acknowledgement, or a request
// that the outbox lists again after its acknowledgement. A failure of one work is reported in
// the result and does not stop the pass.
func (uc *Deliver) Execute(ctx context.Context) (DeliverResult, error) {
	var res DeliverResult
	acked := make(map[int64]bool)
	// blocked marks the works held back as a whole for the rest of the pass, heldChain the chains with a failed request,
	// and registerWaits the works whose register request must wait behind such a chain. tried lists the requests that
	// failed in this pass, which later windows of the outbox do not call again.
	blocked := make(map[string]bool)
	heldChain := make(map[chainKey]bool)
	registerWaits := make(map[string]bool)
	tried := make(map[int64]bool)
	limit := deliverBatch
	for {
		batch, err := uc.outbox.Pending(ctx, limit)
		if err != nil {
			return res, fmt.Errorf("read outbox: %w", err)
		}
		progress := 0
		for _, p := range batch {
			if acked[p.ID] {
				return res, fmt.Errorf("outbox request %d is listed again after its acknowledgement", p.ID)
			}
			if blocked[p.WorkID] || tried[p.ID] {
				continue
			}
			register := p.Outgoing.Kind == outgoingRegister
			if register {
				if registerWaits[p.WorkID] {
					// The registration waits behind a failed chain, and nothing may start before it is confirmed.
					blocked[p.WorkID] = true
					continue
				}
			} else if heldChain[chainOf(p)] {
				continue
			}
			if err := uc.deliverOne(ctx, p); err != nil {
				tried[p.ID] = true
				if errors.Is(err, errFolderNotAdmitted) {
					continue
				}
				if hold, held := errors.AsType[*attemptHold](err); held && !register {
					heldChain[chainOf(p)] = true
					registerWaits[p.WorkID] = registerWaits[p.WorkID] || !hold.passRegister
				} else {
					blocked[p.WorkID] = true
				}
				res.Failed = append(res.Failed, DeliveryFailure{WorkID: p.WorkID, ExecutionRequestID: p.Outgoing.ExecutionRequestID, Err: err.Error()})
				continue
			}
			ackedNow, accepted, err := uc.outbox.AckDelivery(ctx, p.ID)
			if err != nil {
				return res, fmt.Errorf("acknowledge outbox request %d: %w", p.ID, err)
			}
			if ackedNow && accepted && p.Outgoing.Kind == work.OutgoingExecute {
				uc.noteStage(ctx, "delivered", slog.String("work_id", p.WorkID), slog.String("execution_request_id", p.Outgoing.ExecutionRequestID))
			}
			acked[p.ID] = true
			res.Acked++
			progress++
		}
		if len(batch) < limit {
			return res, nil
		}
		if progress == 0 {
			// Every request in the window belongs to a held work or attempt: look further into the outbox.
			limit *= 2
		}
	}
}

// chainKey names the requests whose order is kept: the execute request of an attempt and its cancel carry one
// execution request id of one work. A register request has no id and belongs to no chain.
type chainKey struct{ workID, executionRequestID string }

// chainOf returns the chain a pending request belongs to.
func chainOf(p workstate.Pending) chainKey {
	return chainKey{workID: p.WorkID, executionRequestID: p.Outgoing.ExecutionRequestID}
}

// attemptHold is the failure of one execute or cancel request that comes from the executor: the request is not accepted,
// held, or not confirmed yet, or its answer is lost or names another request. It carries the failure as it was, and tells
// Execute that only the chain of that request waits, and not the work. passRegister marks the hold of an execute request
// for a missing capability of the computer, of an attempt that records it: only such a hold lets a register request of
// the work pass; any other keeps it.
type attemptHold struct {
	err          error
	passRegister bool
}

// Error returns the text of the failure it wraps.
func (h *attemptHold) Error() string { return h.err.Error() }

// Unwrap returns the failure it wraps.
func (h *attemptHold) Unwrap() error { return h.err }

// chainHold marks a failure of the executor for one request as a hold of its chain that keeps the register request.
func chainHold(err error) error { return &attemptHold{err: err} }

// deliverOne calls the executor for one outbox request and records its final report. An error means the request must
// stay unacknowledged. An attemptHold holds back the chain of the request; any other error (a failed register request,
// a failed read or write of the store, a malformed request) holds back the whole work for the pass.
func (uc *Deliver) deliverOne(ctx context.Context, p workstate.Pending) error {
	req := p.Outgoing
	if req.WorkID == "" {
		req.WorkID = p.WorkID
	}
	if req.WorkID != p.WorkID {
		return fmt.Errorf("outbox request names work %q, not %q", req.WorkID, p.WorkID)
	}
	switch req.Kind {
	case outgoingRegister:
		return uc.register(ctx, p.WorkID)
	case work.OutgoingExecute:
		return uc.deliverExecute(ctx, p, req)
	case work.OutgoingExchange:
		return uc.deliverExchange(ctx, p.WorkID, req.ExecutionRequestID)
	case work.OutgoingExchangeReceipt:
		return uc.deliverReceipt(ctx, p.WorkID, req.ExecutionRequestID)
	case work.OutgoingCancel:
		local, err := isLocalAssistantAttempt(ctx, uc.store, p.WorkID, req.ExecutionRequestID)
		if err != nil {
			return err
		}
		if local {
			// Its cancellation intent was written with the local Work transition.
			return nil
		}
		rep, err := uc.executor.Cancel(ctx, req.ExecutionRequestID)
		if aerr := answerFailure(req, rep, err); aerr != nil {
			return chainHold(aerr)
		}
		return uc.record(ctx, p.WorkID, rep)
	default:
		return fmt.Errorf("unknown outbox request kind %q", req.Kind)
	}
}

var errFolderNotAdmitted = errors.New("execute request is waiting for its work folder")

// deliverExecute delivers an execute request: it starts the attempt, probes it when its item is stopping, and
// acknowledges it unsent when the attempt has ended. The executor holding the request is noted, and for an attempt with
// a role or the action schema recorded in the work; the answer that the limits of the provider are used up holds the
// whole work instead (K125).
func (uc *Deliver) deliverExecute(ctx context.Context, p workstate.Pending, req work.Outgoing) error {
	unprepared := ""
	att, err := uc.executeAttempt(ctx, p)
	// Terminal ACKs and stopped-attempt reconciliation need no folder. If
	// the initial read failed, admit conservatively before retrying it.
	if uc.gate != nil && att.needsFolder && !att.workStopped && !att.stopping {
		if uc.gate.CheckFolder(ctx, p.WorkID) != nil {
			return errFolderNotAdmitted
		}
		if err == nil && att.usesFolder {
			waiting, werr := uc.interrupted.AdmitWriter(ctx, p.WorkID, req.ExecutionRequestID)
			if werr != nil {
				return fmt.Errorf("look for the previous writer of %s: %w", req.ExecutionRequestID, werr)
			}
			if waiting {
				uc.notes.Set(req.ExecutionRequestID, work.WaitDetailRunEnd)
				if att.b4 {
					if herr := recordHold(ctx, uc.store, uc.clock, p.WorkID, req.ExecutionRequestID, work.WaitDetailRunEnd); herr != nil {
						return fmt.Errorf("record the hold of %s: %w", req.ExecutionRequestID, herr)
					}
				}
				return errFolderNotAdmitted
			}
		}
		if preparer, ok := uc.gate.(folderPreparer); ok && err == nil && att.usesFolder {
			waiting, detail := preparer.PrepareFolder(ctx, p.WorkID)
			if waiting {
				uc.notes.Set(req.ExecutionRequestID, detail)
				if att.b4 {
					if herr := recordHold(ctx, uc.store, uc.clock, p.WorkID, req.ExecutionRequestID, detail); herr != nil {
						return fmt.Errorf("record the hold of %s: %w", req.ExecutionRequestID, herr)
					}
				}
				return errFolderNotAdmitted
			}
			unprepared = detail
		}
		// Checking the copy can race with a committed Stop. Only the
		// state read after admission can authorize a new Start.
		att, err = uc.executeAttempt(ctx, p)
	}
	if err != nil {
		return err
	}
	if !att.open {
		// The attempt has ended, for instance by a refused registration: the request is acknowledged unsent.
		return nil
	}
	if att.workStopped {
		// The owner stopped the whole work (IMPL-072 P9): no turn of it starts. The item of the attempt stops now, as Stop stops one, instead
		// of waiting for the portion of a tick, and its attempt is then ended the way a stopping attempt is.
		if err := uc.stopAttemptOfStoppedWork(ctx, p.WorkID, req.ExecutionRequestID); err != nil {
			return err
		}
		if att, err = uc.executeAttempt(ctx, p); err != nil {
			return err
		}
		if !att.open {
			return nil
		}
		if !att.stopping {
			return chainHold(fmt.Errorf("execute request %s of a stopped work was not stopped", req.ExecutionRequestID))
		}
	}
	if att.stopping {
		return uc.probeStopped(ctx, p.WorkID, req.ExecutionRequestID)
	}
	if until, now := uc.notes.PausedUntil(req.ExecutionRequestID), nowMs(uc.clock); until > 0 && now > 0 && now < until {
		// Core paused the request by the budget of the service runs until a known moment (OQ-33): it is not sent again
		// before it, so the pass asks Core nothing. The hold of the attempt stays as it was recorded, and, as for any
		// recorded reason, a register request of the work may pass. Without the clock of the host nothing is skipped.
		at := time.UnixMilli(until).UTC().Format(time.RFC3339)
		return &attemptHold{err: fmt.Errorf("deliver %s: paused by the service budget until %s", req.Kind, at), passRegister: att.b4}
	}
	if att.deliveryReview {
		st, err := uc.store.Load(ctx, p.WorkID)
		if err != nil {
			return fmt.Errorf("load delivery review for execute: %w", err)
		}
		watermark := st.Project.DeliveryReviewWatermark()
		observation := uc.deliveryChecks.observeProjectDelivery(ctx, st, nowMs(uc.clock), true)
		current, err := uc.store.Load(ctx, p.WorkID)
		if err != nil {
			return fmt.Errorf("reload delivery review after checking its monitor: %w", err)
		}
		now := nowMs(uc.clock)
		if !current.ProjectDeliveryAttemptCurrent(req.ExecutionRequestID, observation, now) {
			return uc.stopStaleProjectDeliveryReview(ctx, p, req.ExecutionRequestID, now, watermark)
		}
	}
	rep, err := uc.executor.Start(ctx, req)
	if err == nil && rep.ExecutionRequestID != req.ExecutionRequestID {
		// An answer for another request says nothing about this attempt: nothing is recorded, released or classified.
		return chainHold(fmt.Errorf("executor answered execution request %q", rep.ExecutionRequestID))
	}
	passRegister := false
	held := (err != nil && errors.Is(err, workstate.ErrNotAccepted)) || (err == nil && rep.Status == workstate.ExecutionPending)
	if held {
		reason := waitingReason(rep.Reason, err)
		uc.notes.Set(req.ExecutionRequestID, reason)
		if until, paused := budgetPausedUntil(reason); paused {
			// The budget of the service runs frees a place at until: the request waits for it (OQ-33). A moment that is
			// already past notes nothing, so the next pass asks again.
			uc.notes.Pause(req.ExecutionRequestID, until)
		}
		if until, limited := limitsExhausted(rep.Reason, err); limited {
			// The limit of the provider of the computer is used up until until: no attempt of the work starts before
			// that, and the attempt this answer was for stays open, held with the detail of the work hold (K125). The
			// hold of the attempt is that one, so the capability hold below, which would clear it, is not recorded, and
			// the failure holds back the whole work, not the chain of the attempt.
			if herr := recordWorkHold(ctx, uc, p.WorkID, req.ExecutionRequestID, until); herr != nil {
				return fmt.Errorf("record the hold of the work for %s: %w", req.ExecutionRequestID, herr)
			}
			return answerFailure(req, rep, err)
		}
		if att.b4 {
			// The reason is recorded in the work, so the owner reads it on the site and a restart keeps it.
			if herr := recordHold(ctx, uc.store, uc.clock, p.WorkID, req.ExecutionRequestID, reason); herr != nil {
				return fmt.Errorf("record the hold of %s: %w", req.ExecutionRequestID, herr)
			}
			// A request that waits for a capability, and not for a computer, does not hold back a register request.
			passRegister = reason != ""
		}
	} else if err == nil {
		uc.notes.Set(req.ExecutionRequestID, "")
		if att.b4 {
			// The turn goes; the owner still reads why it goes without the dependencies of the project (D-223 item 1).
			if herr := recordHold(ctx, uc.store, uc.clock, p.WorkID, req.ExecutionRequestID, unprepared); herr != nil {
				return fmt.Errorf("release the hold of %s: %w", req.ExecutionRequestID, herr)
			}
		}
	}
	if aerr := answerFailure(req, rep, err); aerr != nil {
		return &attemptHold{err: aerr, passRegister: passRegister}
	}
	switch rep.Status {
	case workstate.ExecutionRunning, workstate.ExecutionSucceeded, workstate.ExecutionFailed,
		workstate.ExecutionUnknownEffect, workstate.ExecutionCancelled:
	case workstate.ExecutionUnknownRequest:
		return chainHold(errors.New("executor did not accept the execute request"))
	default:
		return fmt.Errorf("executor answered with unknown status %q", rep.Status)
	}
	// Save acceptance before the final report can close the attempt. If recording or ACK
	// fails, the outbox still distinguishes this accepted request from an unsent one.
	if err := uc.outbox.MarkDeliveryAccepted(ctx, p.ID); err != nil {
		return fmt.Errorf("remember execute acceptance: %w", err)
	}
	if uc.results.grace.waits(rep, false) {
		return nil // the request is accepted; the reconciliation asks about its run until a certain word comes
	}
	if err := uc.record(ctx, p.WorkID, rep); err != nil {
		return err
	}
	return nil
}

// answerFailure returns why an answer of the executor to the request is no report to record: the call failed, the
// answer names another request, or the executor has the request and has not accepted it yet. It returns nil for a
// report to record.
func answerFailure(req work.Outgoing, rep workstate.ExecutionReport, err error) error {
	if err != nil {
		return fmt.Errorf("deliver %s: %w", req.Kind, err)
	}
	if rep.ExecutionRequestID != req.ExecutionRequestID {
		return fmt.Errorf("executor answered execution request %q", rep.ExecutionRequestID)
	}
	if rep.Status == workstate.ExecutionPending {
		// The executor has the request and has not accepted it yet: the request is not acknowledged, so the
		// next pass sends the same execution request again.
		if rep.Reason != "" {
			// The reason is a fixed word of Core, such as "capability_missing:<name>" when the computer lacks a
			// capability the role needs (B4 item 14); it is shown in the delivery failure and in the log.
			return fmt.Errorf("executor has not accepted the %s request yet (%s)", req.Kind, rep.Reason)
		}
		return fmt.Errorf("executor has not accepted the %s request yet", req.Kind)
	}
	return nil
}

// record records the report of a request. A failure is one of the store, and holds back the whole work.
func (uc *Deliver) record(ctx context.Context, workID string, rep workstate.ExecutionReport) error {
	if err := recordReport(ctx, uc.results, workID, rep); err != nil {
		return fmt.Errorf("record report: %w", err)
	}
	return nil
}

// probeStopped delivers the execute request of an attempt whose item is stopping. The execute is not started: the
// executor is asked for the same execution request with a cancel, and the answer is recorded like any report of the
// attempt. A terminal answer ends the attempt and completes the stop of its stopping item. A running answer means the
// executor holds the request, so it is acknowledged and its status is asked by reconciliation. A pending answer, and
// an unknown request, are not a confirmation: the request stays unacknowledged, and the probe is repeated on the next
// pass; only the chain of the attempt waits meanwhile. The executor keeps a cancel mark for a request it has not seen, so
// an unknown answer is not expected.
func (uc *Deliver) probeStopped(ctx context.Context, workID, executionRequestID string) error {
	rep, err := uc.executor.Cancel(ctx, executionRequestID)
	if err != nil {
		return chainHold(fmt.Errorf("probe stopped attempt: %w", err))
	}
	if rep.ExecutionRequestID != executionRequestID {
		return chainHold(fmt.Errorf("executor answered execution request %q", rep.ExecutionRequestID))
	}
	if rep.Status == workstate.ExecutionPending || rep.Status == workstate.ExecutionUnknownRequest {
		return chainHold(fmt.Errorf("stop of an attempt the executor has not accepted is not confirmed yet (%s)", rep.Status))
	}
	return uc.record(ctx, workID, rep)
}

// stopAttemptOfStoppedWork records, in a stopped work, the stop of the running item of the attempt of the execution request
// (work.State.StopAttemptOfStoppedWork) through the command path of the store, with a receipt. The command id is derived from the request, so a
// repeated delivery meets the same command.
func (uc *Deliver) stopAttemptOfStoppedWork(ctx context.Context, workID, executionRequestID string) error {
	ref := "stop-attempt:" + executionRequestID
	in := work.StopAttemptOfStoppedWorkInput{CommandRef: ref, Origin: holdOrigin, ExecutionRequestID: executionRequestID}
	p, err := bind("StopAttemptOfStoppedWork", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.StopAttemptOfStoppedWork(in)
	})
	if err != nil {
		return err
	}
	if _, err := commit(ctx, uc.store, workID, ref, p); err != nil && !work.IsRefusal(err) {
		return fmt.Errorf("stop the attempt %s of a stopped work: %w", executionRequestID, err)
	}
	return nil
}

func (uc *Deliver) stopStaleProjectDeliveryReview(ctx context.Context, pending workstate.Pending, executionID string, nowMs int64, watermark string) error {
	ref := "stop-stale-delivery-review:" + executionID + ":" + watermark
	in := work.StopAttemptOfStoppedWorkInput{CommandRef: ref, Origin: holdOrigin, ExecutionRequestID: executionID}
	p, err := bind("StopStaleProjectDeliveryReview", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.StopStaleProjectDeliveryReview(in, nowMs, watermark)
	})
	if err != nil {
		return err
	}
	if _, err := commit(ctx, uc.store, pending.WorkID, ref, p); err != nil {
		return err
	}
	att, err := uc.executeAttempt(ctx, pending)
	if err != nil || !att.open {
		return err
	}
	if !att.stopping {
		return chainHold(errors.New("stale project delivery review has not stopped"))
	}
	return uc.probeStopped(ctx, pending.WorkID, executionID)
}

// register hands the work of a register request to the registrar. The work is loaded when it is
// delivered, so the registrar receives the configuration the store holds now; a registrar that is not
// confirmed leaves the request unacknowledged and holds the attempts of the work. A final refusal of an
// ordinary registration fails every open attempt of the work. A final refusal of a policy-only request is
// stored as that request's outcome and acknowledged without changing any attempt; scheduling remains paused
// until an owner submits a corrected request.
func (uc *Deliver) register(ctx context.Context, workID string) error {
	if uc.registrar == nil {
		return errors.New("register work: no registrar is configured")
	}
	st, err := uc.store.Load(ctx, workID)
	if err != nil {
		return fmt.Errorf("load work for registration: %w", err)
	}
	err = uc.registrar.Register(ctx, st.Work)
	if err == nil {
		// The exchange of a work is announced only by Core's answer about its audience, never by the answer to its registration: it is asked
		// here, for a work of the protocol of version 8 with a cooperator. The answer to the registration is what turns those on for a new work,
		// so the work is read again after it. No answer leaves the exchange of the work as it was; it is asked again before every delivery.
		if now, lerr := uc.store.Load(ctx, workID); lerr == nil && now.Work.Coop && now.Work.Handoff {
			_, _ = uc.confirmAudience(ctx, workID)
		}
		return nil
	}
	policyRefusal, policyFinal := errors.AsType[*workstate.PolicyRegistrationRefusedError](err)
	if policyFinal {
		recorder, ok := uc.store.(workstate.PolicyRegistrationRefuser)
		if !ok {
			return errors.New("register policy work: no durable refusal recorder is configured")
		}
		if err := recorder.RefusePolicyRegistration(ctx, workID, st.Work.ConfigRevision, policyRefusal.Reason); err != nil {
			return fmt.Errorf("record policy refusal for revision %q: %w", st.Work.ConfigRevision, err)
		}
		return nil
	}
	refused, final := errors.AsType[*workstate.RefusedError](err)
	if !final {
		return fmt.Errorf("register work: %w", err)
	}
	for _, a := range st.Attempts {
		if a.Outcome != work.OutcomeOpen {
			continue
		}
		rep := workstate.ExecutionReport{ExecutionRequestID: a.ExecutionRequestID, Status: workstate.ExecutionFailed, Reason: refused.Reason}
		if err := recordReport(ctx, uc.results, workID, rep); err != nil {
			return fmt.Errorf("fail attempt %q of the refused registration: %w", a.ExecutionRequestID, err)
		}
	}
	return nil
}

// attemptState is what the store holds about the attempt of an execute request: whether the attempt is still
// open, and whether its item is stopping on that attempt.
type attemptState struct {
	open        bool
	stopping    bool
	needsFolder bool
	// usesFolder is unset for a member whose role was granted no folder: its turn does not wait for the dependencies of the project.
	usesFolder     bool
	deliveryReview bool
	// workStopped marks an attempt of a work its owner stopped (work.State.StopWork) whose item the portions of the stop have not reached yet.
	workStopped bool
	// b4 marks an attempt of a run with a role or the action schema, the same mark that tells a structured report
	// (reportTransition). Only such an attempt records the hold of the executor in the work and lets a register
	// request pass it for a missing capability; the hold of an older run is only a note, and keeps the register request.
	b4 bool
}

// executeAttempt returns the state of the attempt of an execute request. Schedule writes the attempt and its
// execute request together, so an execute request without its attempt is an error. A request whose attempt has
// ended is never started, because the executor would run an attempt the work no longer tracks.
func (uc *Deliver) executeAttempt(ctx context.Context, p workstate.Pending) (attemptState, error) {
	st, err := uc.store.Load(ctx, p.WorkID)
	if err != nil {
		return attemptState{needsFolder: true}, fmt.Errorf("load work for execute: %w", err)
	}
	for _, a := range st.Attempts {
		if a.ExecutionRequestID != p.Outgoing.ExecutionRequestID {
			continue
		}
		att := attemptState{open: a.Outcome == work.OutcomeOpen}
		att.deliveryReview = st.ProjectDeliveryReview(a.ExecutionRequestID)
		att.needsFolder = att.open && uc.gate != nil && st.AttemptNeedsFolder(a.ExecutionRequestID)
		att.usesFolder = grantedWorkspace(st, a) != workbridgev1.WorkspaceNone
		for _, participant := range st.Work.Participants {
			if participant.ID == a.ParticipantID {
				att.usesFolder = att.usesFolder && !participant.Kind.Service()
				break
			}
		}
		if snap, ok := st.AttemptSnapshot(a.ExecutionRequestID); ok {
			att.b4 = snap.Schema || snap.Role != ""
		}
		if it, ok := st.Item(a.ItemID); ok {
			att.stopping = it.State == work.ItemStopping && it.Generation == a.Generation
		}
		att.workStopped = st.ExecutionStopped(a.ItemID) && !att.stopping
		return att, nil
	}
	return attemptState{}, fmt.Errorf("execute request %q has no attempt in work %q", p.Outgoing.ExecutionRequestID, p.WorkID)
}

// deliverExchange hands the exchange id of the work workID to the other work it names, on this computer (IMPL-072 A8): the receiving work records it
// under the id of the sender, so a repeated delivery records it once, and the sending work records the outcome. A work that is not in this store, or is
// another owner's, and a work that takes no exchange, refuse it, and the sender keeps the reason; nothing is sent anywhere else. A failure of the store
// keeps the request in the outbox.
func (uc *Deliver) deliverExchange(ctx context.Context, workID, exchangeID string) error {
	src, err := uc.store.Load(ctx, workID)
	if err != nil {
		return fmt.Errorf("load work %q: %w", workID, err)
	}
	x, ok := src.Exchange(exchangeID)
	if !ok || !x.Out || x.State != work.ExchangeSent {
		return nil
	}
	now := nowMs(uc.clock)
	if now <= 0 {
		now = x.AtMs
	}
	reason, confirm := "", false
	target, err := uc.store.Load(ctx, x.PeerWorkID)
	switch {
	case errors.Is(err, workstate.ErrUnknownWork) || (err == nil && target.Work.ID == ""):
		reason = work.ExchangeNotHere
	case err != nil:
		// A failure of the store is no answer: the request stays in the outbox and is delivered again.
		return fmt.Errorf("load work %q: %w", x.PeerWorkID, err)
	case received(target, workID, x.ID):
		// An earlier pass recorded it in the receiving work. Still pending: the second phase did not end, and it runs now. Closed by the audience:
		// that refusal is the outcome. Otherwise it was delivered and only the outcome is recorded; nothing is handed over again.
		switch y, _ := target.Exchange(x.ID); {
		case y.State == work.ExchangePending:
			confirm = true
		case y.State == work.ExchangeRefused && y.Text == "" && (y.Reason == work.ExchangeNotPersonal || y.Reason == work.ExchangeUnconfirmed || y.Reason == work.ExchangeNotAccepted):
			reason = y.Reason
		}
	default:
		// The delivery has two phases (D-148 item 9: only between personal works of the owner). First Core confirms the audience of both works,
		// and the receiving work records the exchange as pending: its words reach no cooperator, no data and no export. Then Core is asked again,
		// after that record, and only that answer delivers it (confirmExchange). No answer keeps the request in the outbox, and nothing is
		// delivered meanwhile; an answer that is not allowed refuses the exchange with its reason.
		if reason, err = uc.confirmAudience(ctx, workID, x.PeerWorkID); err != nil {
			return err
		}
		if reason != "" {
			break
		}
		in := work.ReceiveExchangeInput{CommandRef: "wx-recv:" + x.ID, Origin: reportOrigin, FromWorkID: workID, FromOwnerID: src.Work.OwnerID, Exchange: x, NowMs: now}
		// The time is the clock of this pass and not a part of the command: a delivery repeated after a failure names the same command.
		fp := in
		fp.NowMs = 0
		p, err := bind("ReceiveExchange", fp, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) { return s.ReceiveExchange(in) })
		if err != nil {
			return err
		}
		p = p.settle(settleEnv{ref: in.CommandRef, origin: reportOrigin, nowMs: now})
		if _, err := commit(ctx, uc.store, x.PeerWorkID, in.CommandRef, p); err != nil {
			if !work.IsRefusal(err) {
				return err
			}
			reason = work.RefusalCode(err)
			if reason == "" {
				reason = work.ExchangeNotAccepted
			}
		} else {
			confirm = true
		}
	}
	if confirm {
		if reason, err = uc.confirmExchange(ctx, workID, x.PeerWorkID, x.ID, now); err != nil {
			return err
		}
	}
	settle := work.SettleExchangeInput{CommandRef: "wx-settle:" + x.ID, Origin: reportOrigin, ExchangeID: x.ID, Delivered: reason == "", Reason: reason}
	p, err := bind("SettleExchange", settle, x.SourceItemID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) { return s.SettleExchange(settle) })
	if err != nil {
		return err
	}
	// A refused delivery wakes the cooperator of the sending work (signal work_exchange_changed), so Settle follows the outcome as every command.
	p = p.settle(settleEnv{ref: settle.CommandRef, origin: reportOrigin, nowMs: now})
	if _, err := commit(ctx, uc.store, workID, settle.CommandRef, p); err != nil && !work.IsRefusal(err) {
		return err
	}
	return nil
}

// confirmExchange is the second phase of the delivery of the exchange id from the work from to the work to (D-148 item 9): Core is asked again
// about the audience of both works, after the receiving work recorded the exchange as pending, and its answer delivers the exchange (received,
// told to the cooperator) or closes it without its words (refused with the code). It returns "" for a delivered exchange, or the reason of the
// refusal. No answer is an error: the exchange stays pending, the request stays in the outbox, and the next pass asks again.
func (uc *Deliver) confirmExchange(ctx context.Context, from, to, id string, now int64) (string, error) {
	reason, err := uc.confirmAudience(ctx, from, to)
	if err != nil {
		return "", err
	}
	in := work.ConfirmExchangeInput{CommandRef: "wx-conf:" + id, Origin: reportOrigin, FromWorkID: from, ExchangeID: id, Allowed: reason == "", Reason: reason}
	p, err := bind("ConfirmExchange", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) { return s.ConfirmExchange(in) })
	if err != nil {
		return "", err
	}
	p = p.settle(settleEnv{ref: in.CommandRef, origin: reportOrigin, nowMs: now})
	if _, err := commit(ctx, uc.store, to, in.CommandRef, p); err != nil {
		if !work.IsRefusal(err) {
			return "", err
		}
		return work.ExchangeNotAccepted, nil
	}
	target, err := uc.store.Load(ctx, to)
	if err != nil {
		return "", fmt.Errorf("load work %q: %w", to, err)
	}
	// The outcome is what the receiving work holds now: a work that took no exchange any more closed it although Core allowed it.
	if y, ok := target.Exchange(id); ok && y.State == work.ExchangeRefused {
		if y.Reason == "" {
			return work.ExchangeNotAccepted, nil
		}
		return y.Reason, nil
	}
	return "", nil
}

// received reports whether the work target holds the exchange id received from the work from.
func received(target work.State, from, id string) bool {
	y, ok := target.Exchange(id)
	return ok && !y.Out && y.PeerWorkID == from
}

// confirmAudience asks Core about the audience of the works and records its answer for each: an allowed work takes and sends exchanges, any other
// answer turns them off. It returns "" when every work is allowed, or the reason of the refusal: work_not_personal when Core answered that a work
// has another person in its conversation, access_unconfirmed when Core could not confirm one, refused the question, or the delivery has no way
// to ask. An error is no answer (a failure of the transport or of the store): the caller keeps its request and delivers nothing.
func (uc *Deliver) confirmAudience(ctx context.Context, workIDs ...string) (string, error) {
	if uc.audience == nil {
		return work.ExchangeUnconfirmed, nil
	}
	answers, err := uc.audience.ExchangeAudience(ctx, workIDs...)
	if err != nil {
		if _, final := errors.AsType[*workstate.RefusedError](err); !final {
			return "", fmt.Errorf("ask the audience of the exchange: %w", err)
		}
		answers = nil
	}
	reason := ""
	for i, id := range workIDs {
		outcome := workbridgev1.ExchangeAudienceUnconfirmed
		if i < len(answers) && answers[i].WorkID == id {
			outcome = answers[i].Outcome
		}
		allowed := outcome == workbridgev1.ExchangeAudienceAllowed
		if rec, ok := uc.store.(exchangeRecorder); ok {
			if err := rec.SetExchange(ctx, id, allowed); err != nil && !errors.Is(err, workstate.ErrUnknownWork) {
				return "", fmt.Errorf("record the audience of work %q: %w", id, err)
			}
		}
		switch {
		case allowed:
		case outcome == workbridgev1.ExchangeAudienceNotPersonal:
			reason = work.ExchangeNotPersonal
		case reason == "":
			reason = work.ExchangeUnconfirmed
		}
	}
	return reason, nil
}

// deliverReceipt tells the other work of the exchange id the state the exchange has now in the work workID (IMPL-072 A8 step 4): the other work moves
// its copy forward to that state. The command is named by the exchange and the state, so a repeated receipt, or one of a state an earlier receipt
// already carried, changes nothing. A work that is no more in this store, or that refuses the receipt, ends it: the state stays where the sending
// work keeps it and nothing is sent anywhere else. A failure of the store keeps the request in the outbox.
func (uc *Deliver) deliverReceipt(ctx context.Context, workID, exchangeID string) error {
	src, err := uc.store.Load(ctx, workID)
	if err != nil {
		return fmt.Errorf("load work %q: %w", workID, err)
	}
	x, ok := src.Exchange(exchangeID)
	if !ok || !work.ExchangeStateKnown(x.State) || x.State == work.ExchangeSent || x.State == work.ExchangeDelivered || x.State == work.ExchangePending || x.State == work.ExchangeReceived {
		return nil
	}
	peer, err := uc.store.Load(ctx, x.PeerWorkID)
	if err != nil {
		if errors.Is(err, workstate.ErrUnknownWork) {
			return nil
		}
		return fmt.Errorf("load work %q: %w", x.PeerWorkID, err)
	}
	if y, ok := peer.Exchange(x.ID); ok && y.PeerWorkID == workID && (y.State == work.ExchangeRefused || work.ExchangeMoves(x.State, y.State)) {
		// The other work has this state already (an earlier pass delivered the receipt and failed to acknowledge it): nothing is asked or sent.
		return nil
	}
	// A receipt carries the state and a code of the delivery: no words. The words of a cooperator that refused (its reason) pass to the other work
	// only when Core confirms the audience of both works now, as for an exchange (D-148 item 9); otherwise the state passes without them. No answer
	// keeps the receipt in the outbox.
	reason := x.Reason
	if !workbridgev1.ExchangeReasonCode(reason) {
		denied, err := uc.confirmAudience(ctx, workID, x.PeerWorkID)
		if err != nil {
			return err
		}
		if denied != "" {
			reason = ""
		}
	}
	in := work.ExchangeReceiptInput{CommandRef: "wx-rcpt:" + x.ID + ":" + x.State, Origin: reportOrigin, FromWorkID: workID, ExchangeID: x.ID, State: x.State, Reason: reason}
	p, err := bind("NoteExchangeReceipt", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.NoteExchangeReceipt(in)
	})
	if err != nil {
		return err
	}
	p = p.settle(settleEnv{ref: in.CommandRef, origin: reportOrigin, nowMs: nowMs(uc.clock)})
	if _, err := commit(ctx, uc.store, x.PeerWorkID, in.CommandRef, p); err != nil && !work.IsRefusal(err) {
		return err
	}
	return nil
}
