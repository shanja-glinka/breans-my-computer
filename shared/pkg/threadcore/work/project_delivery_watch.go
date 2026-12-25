package work

import (
	"fmt"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

const projectDeliveryFailure = "delivery_failure"

// EventProjectDeliveryObserved records a newer conclusive observation of the exact accepted checkout.
const EventProjectDeliveryObserved EventKind = "project_delivery_observed"

// EventProjectDeliveryFollowupBlocked records that the original pinned checkout is no longer available for its follow-up.
const EventProjectDeliveryFollowupBlocked EventKind = "project_delivery_followup_blocked"

const staleDeliveryFollowupBlocker = "The checkout pinned to the delivery follow-up is unavailable. Confirm the intended checkout before a new verification."

// ProjectDeliveryWatch is the most recent observation of one accepted checkout.
// Failure keeps the first evidence of an unresolved episode stable across receipts.
type ProjectDeliveryWatch struct {
	Revision           string
	Latest             ProjectDeliveryObservation
	Failure            ProjectDeliveryObservation
	AlertVersion       int64
	Addressed          bool
	InvalidatedReceipt string
}

// ProjectDeliveryBasis binds a host observation to the independent proof and checkout it checks.
type ProjectDeliveryBasis struct {
	ProofID            string
	Revision           string
	ResourceGeneration int64
	Proof              ProjectDeliveryProof
}

// ProjectDeliveryCheckout pins the worktree that justified one independent delivery follow-up.
type ProjectDeliveryCheckout struct {
	Revision           string
	ResourceGeneration int64
	ProofID            string
}

// ProjectFollowupCheckout returns the pinned worktree for an item on a delivery follow-up board.
func (s State) ProjectFollowupCheckout(itemID string) (ProjectDeliveryCheckout, bool) {
	if s.Project != nil {
		if i := s.itemIndex(itemID); i >= 0 {
			if g := s.Project.group(s.Items[s.assignmentRoot(i)].ID); g >= 0 && s.Project.Groups[g].DeliveryFollowup != nil {
				return *s.Project.Groups[g].DeliveryFollowup, true
			}
		}
	}
	return ProjectDeliveryCheckout{}, false
}

// Matches compares a host-observed checkout with the version and resource generation of the follow-up.
func (pin ProjectDeliveryCheckout) Matches(revision string, generation int64) bool {
	return pin.Revision == revision && pin.ResourceGeneration == generation
}

func (s State) staleDeliveryFollowup() int {
	for i, g := range s.Project.Groups {
		if pin := g.DeliveryFollowup; pin != nil && g.Blocker == "" &&
			(s.Resource == nil || !pin.Matches(s.Project.ObservedRevision, s.Resource.Generation)) {
			return i
		}
	}
	return -1
}

func (p *Project) blockStaleDeliveryFollowup(group int) {
	if p.Groups[group].Blocker != "" {
		return
	}
	p.Groups[group].Blocker = staleDeliveryFollowupBlocker
	if pin := p.Groups[group].DeliveryFollowup; pin != nil && pin.Revision == p.ObservedRevision {
		p.ObservedRevision = ""
	}
	p.Version++
	p.AlertVersion = p.Version
}

// ProjectDeliveryCheck carries the host's read-only observation into the Work transaction.
type ProjectDeliveryCheck struct {
	Basis       ProjectDeliveryBasis
	Observation ProjectDeliveryObservation
}

// ProjectDeliveryBasis returns the latest independent proof of the current
// checkout in a running continuous project. The scoped recheck may still
// observe that checkout while an independent follow-up is pending.
func (s State) ProjectDeliveryBasis() (ProjectDeliveryBasis, bool) {
	p := s.Project
	if !s.registered() || p == nil || !p.Continuous || p.Draining || p.Paused || p.Finalized || p.Remainder ||
		p.CompositionPending || p.Delivery == "" || p.ObservedRevision == "" || s.Stopped() || s.Hold != nil || s.Resource == nil ||
		s.Resource.State != ResourceActive || s.Resource.Blocked != "" {
		return ProjectDeliveryBasis{}, false
	}
	proofs := make(map[string]struct{}, len(p.Groups))
	for _, g := range p.Groups {
		if g.VerifiedBy != "" && g.CheckedRevision == p.ObservedRevision {
			proofs[g.VerifiedBy] = struct{}{}
		} else if pin := g.DeliveryFollowup; pin != nil && pin.Matches(p.ObservedRevision, s.Resource.Generation) {
			proofs[pin.ProofID] = struct{}{}
		}
	}
	var basis ProjectDeliveryBasis
	for _, a := range s.Attempts {
		if _, ok := proofs[a.ID]; !ok || a.Result == nil {
			continue
		}
		proof := a.Result.Delivery
		if !proof.SatisfiesMonitor(p.Delivery, p.DeliveryMonitor) || !strings.HasPrefix(p.ObservedRevision, proof.Version+":") {
			continue
		}
		if proof.ObservedAtMs > basis.Proof.ObservedAtMs {
			basis = ProjectDeliveryBasis{ProofID: a.ID, Revision: p.ObservedRevision, ResourceGeneration: s.Resource.Generation, Proof: *proof}
		}
	}
	return basis, basis.ProofID != ""
}

// ProjectDeliveryChanged reports whether the host observation can move the
// watch forward. Tick checks it again with the state locked.
func (s State) ProjectDeliveryChanged(c ProjectDeliveryCheck, nowMs int64) bool {
	basis, ok := s.ProjectDeliveryBasis()
	if !ok || c.Basis != basis {
		return false
	}
	at := basis.Proof.ObservedAtMs
	if w := s.Project.DeliveryWatch; w != nil && w.Revision == basis.Revision {
		at = max(at, w.Latest.Proof.ObservedAtMs)
	}
	o := c.Observation
	return o.Proof.ObservedAtMs > at && o.Proof.Version == basis.Proof.Version && o.Proof.Scope == basis.Proof.Scope &&
		o.Valid(s.Project.Delivery, s.Project.DeliveryMonitor, nowMs)
}

func (s *State) observeProjectDelivery(cmd TickInput) Event {
	p := s.Project
	c := cmd.Delivery
	w := p.DeliveryWatch
	if w == nil || w.Revision != c.Basis.Revision {
		w = &ProjectDeliveryWatch{Revision: c.Basis.Revision}
		p.DeliveryWatch = w
	}
	wasFailed := w.Latest.Failed != ""
	w.Latest = c.Observation
	isFailed := w.Latest.Failed != ""
	if isFailed != wasFailed || isFailed && !w.Addressed && (w.Latest.Failed != w.Failure.Failed || w.InvalidatedReceipt != "") {
		w.Failure = ProjectDeliveryObservation{}
		w.Addressed = false
		w.InvalidatedReceipt = ""
		p.Version++
		if isFailed {
			w.Failure = c.Observation
			w.AlertVersion = p.Version
		}
	}
	return newEvent(s, EventProjectDeliveryObserved, "", cmd.CommandRef, cmd.Origin)
}

func (p Project) deliveryFailed() bool {
	return p.DeliveryWatch != nil && p.DeliveryWatch.Revision == p.ObservedRevision && p.DeliveryWatch.Latest.Failed != ""
}

func (p Project) deliveryReviewCurrent(r ProjectReview) bool {
	return p.Continuous && !p.Draining && !p.Paused && !p.CompositionPending && p.deliveryFailed() &&
		!p.DeliveryWatch.Addressed && p.DeliveryWatch.InvalidatedReceipt == "" && r.DeliveryFailure == p.DeliveryWatch.Failure.Proof.ReceiptDigest
}

// DeliveryReviewWatermark identifies the receipt in the ledger before the host starts a monitor read.
func (p *Project) DeliveryReviewWatermark() string {
	if p != nil && p.DeliveryWatch != nil {
		return p.DeliveryWatch.Latest.Proof.ReceiptDigest
	}
	return ""
}

func (p *Project) invalidateDeliveryReview(r ProjectReview, watermark string) {
	if p.deliveryReviewCurrent(r) && watermark == p.DeliveryReviewWatermark() {
		p.DeliveryWatch.InvalidatedReceipt = watermark
	}
}

func (s State) deliveryReviewRunnable(r ProjectReview, nowMs int64) bool {
	return r.Version == s.Project.Version && s.Project.deliveryReviewCurrent(r) && s.Project.DeliveryWatch.Latest.Proof.Fresh(nowMs)
}

// ProjectDeliveryReviewCandidate identifies an available representative's queued delivery review for the host to recheck.
func (s State) ProjectDeliveryReviewCandidate(nowMs int64) string {
	if s.Project == nil || s.Stopped() || s.Hold != nil || s.activeCount(s.Work.RepresentativeID) >= s.Work.Limits.MaxParallelPerParticipant {
		return ""
	}
	for _, i := range s.readyFor(s.Work.RepresentativeID) {
		id := s.Items[i].ID
		if j := s.Project.review(id); j >= 0 {
			review := s.Project.Reviews[j]
			if review.Cause == projectDeliveryFailure && s.deliveryReviewRunnable(review, nowMs) {
				return id
			}
		}
	}
	return ""
}

func (s State) staleDeliveryReview(nowMs int64) int {
	for _, review := range s.Project.Reviews {
		if review.Cause != projectDeliveryFailure || review.CompletedMs != 0 || review.Unconfirmed ||
			s.deliveryReviewRunnable(review, nowMs) {
			continue
		}
		if i := s.itemIndex(review.ItemID); i >= 0 {
			it := s.Items[i]
			if it.State == ItemReady || it.State == ItemAccepted || it.State == ItemWaiting && it.WaitReason != WaitExecutor {
				return i
			}
		}
	}
	return -1
}

func (s *State) retireDeliveryReview(i int, ref string, origin threadcore.Origin, nowMs int64) Event {
	j := s.Project.review(s.Items[i].ID)
	s.Project.Reviews[j].CompletedMs = nowMs
	event, _ := stopOne(s, i, ref, origin)
	return event
}

func (p *Project) recordAcceptedDelivery(proof *ProjectDeliveryProof) {
	if p.Delivery == "" || !p.AcceptsDeliveryProof(proof) || !strings.HasPrefix(p.ObservedRevision, proof.Version+":") {
		return
	}
	if w := p.DeliveryWatch; w != nil && w.Revision == p.ObservedRevision && proof.ObservedAtMs <= w.Latest.Proof.ObservedAtMs {
		return
	}
	p.DeliveryWatch = &ProjectDeliveryWatch{
		Revision: p.ObservedRevision,
		Latest:   ProjectDeliveryObservation{Proof: *proof},
	}
}

// ProjectDeliveryReview identifies the host check required before the lead can
// publish an automatic delivery notice or its follow-up decision.
func (s State) ProjectDeliveryReview(executionID string) bool {
	a := s.attemptIndex(executionID)
	if s.Project == nil || a < 0 {
		return false
	}
	i := s.Project.review(s.Attempts[a].ItemID)
	return i >= 0 && s.Project.Reviews[i].Cause == projectDeliveryFailure
}

// ProjectDeliveryAttemptCurrent fences an already queued delivery review before dispatch.
func (s State) ProjectDeliveryAttemptCurrent(executionID string, observation *ProjectDeliveryCheck, nowMs int64) bool {
	return observation != nil && s.projectDeliveryAttemptRunnable(executionID, nowMs) &&
		s.ProjectDeliveryReviewCurrent(*observation, nowMs)
}

func (s State) projectDeliveryAttemptRunnable(executionID string, nowMs int64) bool {
	if !s.ProjectDeliveryReview(executionID) || s.ResultDisposition(executionID) != threadcore.DispositionJudge {
		return false
	}
	a := s.Attempts[s.attemptIndex(executionID)]
	r := s.Project.Reviews[s.Project.review(a.ItemID)]
	return s.deliveryReviewRunnable(r, nowMs)
}

// StopStaleProjectDeliveryReview stops the delivery attempt the host could no
// longer authorize, preserving normal cancellation and reconciliation.
func (s State) StopStaleProjectDeliveryReview(cmd StopAttemptOfStoppedWorkInput, nowMs int64, watermark string) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.Origin != threadcore.OriginSystem || nowMs <= 0 || !s.ProjectDeliveryReview(cmd.ExecutionRequestID) ||
		s.ResultDisposition(cmd.ExecutionRequestID) != threadcore.DispositionJudge {
		return s, nil, nil, nil
	}
	if s.projectDeliveryAttemptRunnable(cmd.ExecutionRequestID, nowMs) && watermark != s.Project.DeliveryReviewWatermark() {
		return s, nil, nil, nil
	}
	next := s.clone()
	item := next.Attempts[next.attemptIndex(cmd.ExecutionRequestID)].ItemID
	r := &next.Project.Reviews[next.Project.review(item)]
	if next.deliveryReviewRunnable(*r, nowMs) {
		next.Project.invalidateDeliveryReview(*r, watermark)
	}
	r.CompletedMs = nowMs
	event, out := stopOne(&next, next.itemIndex(item), cmd.CommandRef, cmd.Origin)
	var outgoing []Outgoing
	if out != nil {
		outgoing = append(outgoing, *out)
	}
	return next, []Event{event}, outgoing, nil
}

// ProjectDeliveryReviewCurrent reports whether a fresh read still confirms the
// open failure for the current accepted checkout.
func (s State) ProjectDeliveryReviewCurrent(c ProjectDeliveryCheck, nowMs int64) bool {
	basis, ok := s.ProjectDeliveryBasis()
	if !ok || basis != c.Basis || !s.Project.deliveryFailed() {
		return false
	}
	o := c.Observation
	w := s.Project.DeliveryWatch
	latest := w.Latest.Proof
	current := o.Proof.ObservedAtMs > latest.ObservedAtMs ||
		o.Proof.ObservedAtMs == latest.ObservedAtMs && o.Proof.ReceiptDigest == latest.ReceiptDigest
	return o.Failed == w.Failure.Failed && current &&
		o.Proof.Version == basis.Proof.Version && o.Proof.Scope == basis.Proof.Scope &&
		o.Valid(s.Project.Delivery, s.Project.DeliveryMonitor, nowMs)
}

func (s *State) decideProjectDelivery(r ProjectReview, cmd RecordResultInput) error {
	p := s.Project
	w := p.DeliveryWatch
	e := cmd.Evidence
	if !p.deliveryReviewCurrent(r) || len(e) != 2 || e[0] != "report" || e[1] != r.DeliveryFailure || !strings.Contains(cmd.Text, r.DeliveryFailure) {
		return projectError("submit report and cite the exact current delivery receipt in the report text and as separate evidence")
	}
	if i := s.projectDeliveryFollowup(r); i >= 0 {
		g := &p.Groups[i]
		g.DeliveryFollowup = &ProjectDeliveryCheckout{Revision: p.ObservedRevision, ResourceGeneration: s.Resource.Generation, ProofID: g.VerifiedBy}
		g.reopenForCheck(g.VerifiedBy, false)
		g.Priority = 3
		g.Reason = fmt.Sprintf("%s\nIndependent delivery follow-up requested by %s. %s", g.Reason, s.Work.RepresentativeID, w.Failure.failureDescription())
		p.Version++
	}
	w.Addressed = true
	return nil
}

// A confirmed report can open only the original independent verification
// lane. Recovery for a lost report never resumes its unconfirmed decision.
func (s State) projectDeliveryFollowup(r ProjectReview) int {
	if r.Cause != projectDeliveryFailure || r.RecoveryOf != "" || !s.Project.deliveryReviewCurrent(r) || r.Version != s.Project.Version {
		return -1
	}
	basis, ok := s.ProjectDeliveryBasis()
	if !ok {
		return -1
	}
	for i, g := range s.Project.Groups {
		if g.VerifiedBy == basis.ProofID && s.safeProjectRetry(g.Board) {
			return i
		}
	}
	return -1
}

func (s State) projectDeliveryObservationAllowed(cmd TickInput) bool {
	return cmd.Delivery != nil && cmd.Origin == threadcore.OriginSystem && s.ProjectDeliveryChanged(*cmd.Delivery, cmd.NowMs)
}
