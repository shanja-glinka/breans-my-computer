package work

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// The checks of a batch (IMPL-072 A6, A7; D-134 keeps the checks of each result). A batch is the parts one delegation handed out
// in one step (DelegateParts): the children of one item accepted by one command, never obligations taken from requests. A batch
// needs its checks when a role of one of its parts has a check of the batch (RoleSpec.BatchCheck, set at registration from the
// tools of the role). The review of a result handed in for a part of such a batch, or for a fix of one, is held (Item.ReviewHeld)
// until the batch has passed its checks on its version or they may not run without the owner: only then is the review item opened, so a
// reviewer never judges a version the computer has not checked (A7.1). When every part is handed in (a part waiting for its fix
// counts when every open fix of it is), the work core of the computer fixes the version of the tree, journals the intent, runs
// the checks once on that version and journals the outcome here ([BatchMark]); the cooperator gets [SignalBatchChecked], and the
// author of the parts and the reviewers of the parts read the outcome in their data layer as a fact of the computer. accept_part
// of its parts is refused with [CodeBatchUnverified] (A7.1) until the batch has passed, and then on any other version of the tree
// than the one it passed on (A7.5); a check the owner refused, or one of another author the owner has not enabled yet (D-233), lets
// the review and the acceptance go on, with the outcome saying the batch is not checked. Returning a part to its executor or a diagnostic task stays the cooperator's decision (A7.2). An outcome
// whose version changed afterwards is journalled again as [BatchStale] and is never carried over to the new version (A7.5, T18).
// Only a work of the protocol of version 8 (Work.Handoff) has them; the records of the runs are kept by the work core.

const (
	// EventBatchCheckStarted records that the computer fixed the version of a batch and is about to run its checks: the intent is
	// journalled before any program runs (A6.4).
	EventBatchCheckStarted EventKind = "batch_check_started"
	// EventBatchChecked records the outcome of the checks of a batch on the version the computer fixed, or that an earlier outcome
	// went stale.
	EventBatchChecked EventKind = "batch_checked"
)

// SignalBatchChecked tells the cooperator the outcome of the checks of a batch (IMPL-072 A7). Its item is the item that delegated
// the batch and its Detail starts with the outcome.
const SignalBatchChecked SignalKind = "batch_checked"

// CodeBatchUnverified is the code of ErrInvalidTransition for accept_part of a part whose batch has not passed its checks on its
// current version (IMPL-072 A7.1).
const CodeBatchUnverified = "batch_unverified"

// The outcomes of the checks of a batch.
const (
	// BatchRunning is the mark of a batch whose checks run now on the version the mark names.
	BatchRunning = "running"
	// BatchPassed is the outcome of a batch whose every check ran on the fixed version and passed.
	BatchPassed = "passed"
	// BatchFailed is the outcome of a batch with a check that failed, or that left processes the computer could not stop.
	BatchFailed = "failed"
	// BatchTimedOut is the outcome of a batch with a check that did not finish in its time.
	BatchTimedOut = "timed_out"
	// BatchNotRun is the outcome of a batch with a check that could not run: no version could be fixed, the program did not start,
	// or the computer stopped during the run.
	BatchNotRun = "not_run"
	// BatchRefused is the outcome of a batch with a check that may not run without the owner's word: the owner refused it (D-137), or
	// another person wrote it and the owner has not enabled it yet (D-233). The batch is not checked, and its acceptance goes on; the
	// detail says which of the two it is.
	BatchRefused = "refused"
	// BatchStale marks an outcome whose version changed: it no longer holds for the batch.
	BatchStale = "stale"
)

// batchStride is the distance between the acceptances of two parts of one step: DelegateParts journals item_accepted and then
// item_assigned or item_queued for every part, so the parts of one step are accepted two events apart, and the item_delegated event
// of a later step always lies between two steps.
const batchStride = 2

// Batch is the parts one delegation handed out in one step. ID is the item that delegated them and the sequence of the
// item_delegated event of the step; Ready reports that every part is handed in, a part that waits for its fix when every open fix
// of it is; Required that a role of a part has a check of the batch in a work of the protocol of version 8; Settled that every part
// is accepted, so nothing of the batch waits for a check; HeldReviews the review items that results of its parts or of their fixes
// wait for until the checks pass (Item.ReviewHeld).
type Batch struct {
	ID           string
	ParentItemID string
	Parts        []string
	Ready        bool
	Required     bool
	Settled      bool
	HeldReviews  []string
}

// BatchMark is the last word of the computer on the checks of a batch: the outcome ([BatchRunning] while they run), the version it
// is bound to, the text of the computer about the checks, and the sequence of the event that recorded it.
type BatchMark struct {
	BatchID string
	Outcome string
	Digest  string
	Detail  string
	Seq     int64
}

// Batches returns the batches of the work in the order of the items that delegated them and of their steps.
func (s State) Batches() []Batch {
	var out []Batch
	for _, p := range s.Items {
		var parts []int
		for i, it := range s.Items {
			// An obligation taken from a request of a colleague is a child as well, but no step of a delegation handed it out.
			if it.ParentID == p.ID && it.internalPart() && it.AcceptedSeq > 0 && it.RequestMessageID == "" {
				parts = append(parts, i)
			}
		}
		slices.SortFunc(parts, func(a, b int) int { return int(s.Items[a].AcceptedSeq - s.Items[b].AcceptedSeq) })
		for len(parts) > 0 {
			n := 1
			for n < len(parts) && s.Items[parts[n]].AcceptedSeq-s.Items[parts[n-1]].AcceptedSeq == batchStride {
				if s.Project.group(p.ID) >= 0 && s.separateProjectBatch(parts[:n], parts[n]) {
					break
				}
				n++
			}
			b := Batch{ID: p.ID + "@" + strconv.FormatInt(s.Items[parts[0]].AcceptedSeq-1, 10), ParentItemID: p.ID, Ready: true, Settled: true}
			for _, i := range parts[:n] {
				it := s.Items[i]
				if it.State == ItemStopping || it.State == ItemStopped || it.State == ItemFailed {
					// A part that was stopped or failed for good is handed in by nobody: the batch is the parts that remain. The step
					// still names the batch, so its id does not change when a part leaves it.
					continue
				}
				b.Parts = append(b.Parts, it.ID)
				b.Ready = b.Ready && s.partHandedIn(i)
				b.Settled = b.Settled && it.State == ItemDone
				b.Required = b.Required || s.batchCheckedRole(it.Role)
				for _, j := range s.batchItems(it.ID) {
					if s.Items[j].ReviewHeld != "" {
						b.HeldReviews = append(b.HeldReviews, s.Items[j].ReviewHeld)
					}
				}
			}
			b.Required = b.Required && s.Work.Handoff
			if len(b.Parts) > 0 {
				out = append(out, b)
			}
			parts = parts[n:]
		}
	}
	return out
}

// partHandedIn reports whether the part at position i is handed in for the checks of its batch: submitted or done, or waiting for
// its fix while every open fix of it is submitted, so the fix is what the checks see.
func (s State) partHandedIn(i int) bool {
	if st := s.Items[i].State; st == ItemSubmitted || st == ItemDone {
		return true
	}
	fixes := 0
	for _, f := range s.Items {
		if f.FixOf == "" || f.ParentID != s.Items[i].ID || !openItem(f) {
			continue
		}
		if f.State != ItemSubmitted {
			return false
		}
		fixes++
	}
	return fixes > 0
}

// batchItems returns the positions of the part with the given id and of the fixes of it: the items whose results the checks of the
// batch see.
func (s State) batchItems(partID string) []int {
	var out []int
	for i, it := range s.Items {
		if it.ID == partID || (it.FixOf != "" && it.ParentID == partID) {
			out = append(out, i)
		}
	}
	return out
}

// batchHoldsReview reports whether the review of the result just handed in for the item at position xi waits for the checks of its
// batch (A7.1): the item is a part of a batch with checks, or a fix of one.
func (s State) batchHoldsReview(xi int) bool {
	b, ok := s.batchOf(s.Items[xi].ID)
	return ok && b.Required
}

// batchCheckedRole reports whether the role has a check of the batch.
func (s State) batchCheckedRole(role string) bool {
	return role != "" && slices.ContainsFunc(s.Work.Roles, func(r RoleSpec) bool { return r.Key == role && r.BatchCheck })
}

// batchOf returns the batch of the part with the given id, of the part a fix revises, or false.
func (s State) batchOf(itemID string) (Batch, bool) {
	if i := s.itemIndex(itemID); i >= 0 && s.Items[i].FixOf != "" {
		itemID = s.Items[i].ParentID
	}
	for _, b := range s.Batches() {
		if slices.Contains(b.Parts, itemID) {
			return b, true
		}
	}
	return Batch{}, false
}

// batchMark returns the mark of the batch, or nil.
func (s State) batchMark(batchID string) *BatchMark {
	if i := slices.IndexFunc(s.BatchMarks, func(m BatchMark) bool { return m.BatchID == batchID }); i >= 0 {
		return &s.BatchMarks[i]
	}
	return nil
}

// batchGate refuses the acceptance of the part at position ii while its batch needs checks and has not passed them on its current
// version (A7.1, A7.5): no outcome yet, an outcome that is no pass, a result handed in after the outcome (a held review), no version
// of the tree fixed for the acceptance (cov), or another version than the one the batch passed on. It reads the mark of the state the
// acceptance is applied to, so a mark written after the version was read is compared as well. A check that may not run without the
// owner lets it go on: a work does not wait for the owner's answer, and the outcome says that the batch is not checked.
func (s State) batchGate(ii int, cov AcceptancePageCoverage) error {
	b, ok := s.batchOf(s.Items[ii].ID)
	if !ok || !b.Required {
		return nil
	}
	m := s.batchMark(b.ID)
	state := "not checked yet"
	switch {
	case m != nil && m.Outcome == BatchRefused:
		return nil
	case m != nil && m.Outcome == BatchPassed && len(b.HeldReviews) > 0:
		state = "a result was handed in after the checks passed"
	case m != nil && m.Outcome == BatchPassed && (!cov.TreeFixed || cov.TreeDigest == ""):
		state = "no version of the tree was fixed for the acceptance"
	case m != nil && m.Outcome == BatchPassed && cov.TreeDigest != m.Digest:
		state = "the tree is now version " + shortDigest(cov.TreeDigest) + ", the checks passed on " + shortDigest(m.Digest)
	case m != nil && m.Outcome == BatchPassed:
		return nil
	case m != nil:
		state = m.Outcome
	}
	return coded(ErrInvalidTransition, CodeBatchUnverified, "the batch %q of part %q has not passed its checks on its current version (%s)", b.ID, s.Items[ii].ID, state)
}

// batchManifest is what the computer said of the checks of the batch of the item, for the author of the parts and the reviewers
// of the parts: one line, or "" for an item of no batch that needs checks.
func (s State) batchManifest(itemID string) string {
	b, ok := s.batchOf(itemID)
	if !ok || !b.Required {
		return ""
	}
	line := fmt.Sprintf("Checks of the batch [%s] by the computer (a fact of the computer, not of an agent): ", frameToken(b.ID))
	m := s.batchMark(b.ID)
	switch {
	case m == nil:
		return line + "not run yet; the batch is not ready for acceptance."
	case m.Outcome == BatchRefused:
		return line + "NOT CHECKED: a check may not run without the owner (" + oneLine(m.Detail, contextAssignLine) + "); the acceptance may go on, and the result must say what stayed unchecked."
	case m.Outcome == BatchPassed && len(b.HeldReviews) > 0:
		return line + "passed on version " + shortDigest(m.Digest) + " before a later hand-in; the checks run again before its review."
	case m.Outcome == BatchPassed:
		return line + "passed on version " + shortDigest(m.Digest) + " (" + oneLine(m.Detail, contextAssignLine) + ")."
	}
	return line + m.Outcome + " on version " + shortDigest(m.Digest) + " (" + oneLine(m.Detail, contextAssignLine) + "); the batch is not ready for acceptance."
}

// shortDigest is the short form of a version, "none" for no version.
func shortDigest(d string) string {
	if d == "" {
		return "none"
	}
	return d[:min(12, len(d))]
}

// BatchCheckInput is the command by which the work core journals the checks of a batch: the intent before the run (Started) or
// the outcome on the version Digest names, with Detail, a bounded text of the computer that names the checks and how each ended.
type BatchCheckInput struct {
	CommandRef string
	Origin     threadcore.Origin
	BatchID    string
	// Digest names the version of the tree the computer fixed; it is empty only for an outcome of [BatchNotRun] that fixed none.
	Digest  string
	Started bool
	Outcome string
	Detail  string
}

// NoteBatchCheck journals the intent or the outcome of the checks of a batch (IMPL-072 A6.4, A7.1) and keeps it as the mark of the
// batch. An outcome raises [SignalBatchChecked] to the cooperator in a work with cooperation, opening its coordination item when
// none is open, and is a fact for the owner otherwise. It changes no item: the outcome does not accept, return or fail a part.
func (s State) NoteBatchCheck(cmd BatchCheckInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if !s.Work.Handoff {
		return s, nil, nil, coded(ErrForbidden, CodeHandoffUnavailable, "work %q did not announce work_handoff_v1 and has no checks of a batch", s.Work.ID)
	}
	i := slices.IndexFunc(s.Batches(), func(b Batch) bool { return b.ID == cmd.BatchID })
	if i < 0 {
		return s, nil, nil, fmt.Errorf("%w: batch %q", ErrNotFound, cmd.BatchID)
	}
	b := s.Batches()[i]
	if !cmd.Started && !slices.Contains([]string{BatchPassed, BatchFailed, BatchTimedOut, BatchNotRun, BatchRefused, BatchStale}, cmd.Outcome) {
		return s, nil, nil, fmt.Errorf("%w: %q is not an outcome of the checks of a batch", ErrInvalid, cmd.Outcome)
	}
	if cmd.Digest == "" && (cmd.Started || (cmd.Outcome != BatchNotRun && cmd.Outcome != BatchRefused)) {
		return s, nil, nil, fmt.Errorf("%w: the checks of a batch name the version they fixed", ErrInvalid)
	}
	next := s.clone()
	kind, outcome := EventBatchChecked, cmd.Outcome
	if cmd.Started {
		kind, outcome = EventBatchCheckStarted, BatchRunning
	}
	ev := newEvent(&next, kind, b.ParentItemID, cmd.CommandRef, cmd.Origin)
	mark := BatchMark{BatchID: b.ID, Outcome: outcome, Digest: cmd.Digest, Detail: boundReason(cmd.Detail), Seq: ev.Seq}
	if m := next.batchMark(b.ID); m != nil {
		*m = mark
	} else {
		next.BatchMarks = append(next.BatchMarks, mark)
	}
	evs := []Event{ev}
	if cmd.Outcome == BatchPassed || cmd.Outcome == BatchRefused {
		evs = append(evs, releaseHeldReviews(&next, b, cmd.CommandRef, cmd.Origin)...)
	}
	if !cmd.Started && next.Work.Coop {
		// A work without the cooperation protocol has no signals (K106); its journal keeps the event.
		r := raiser{next: &next, ref: cmd.CommandRef, origin: cmd.Origin}
		r.raise(SignalBatchChecked, b.ParentItemID, ev.Seq, next.cooperator(), batchDetail(cmd))
		// The signal wakes the cooperator like the signals of Settle do: its coordination item is opened when none is open.
		r.openServing()
		evs = append(evs, r.evs...)
	}
	return next, evs, nil, nil
}

// releaseHeldReviews opens the review items the results of the batch held while its checks had not passed (A7.1): for each result
// still submitted, assigned to the reviewer its role names now; a result no longer submitted, or one no participant may review, only
// loses its hold.
func releaseHeldReviews(next *State, b Batch, ref string, origin threadcore.Origin) []Event {
	var held []int
	for _, id := range b.Parts {
		for _, i := range next.batchItems(id) {
			if next.Items[i].ReviewHeld != "" {
				held = append(held, i)
			}
		}
	}
	return releaseHeld(next, held, ref, origin, "")
}

// batchUnrequiredNote is the line the review of a result carries when its batch lost every check while the review waited: the
// computer did not check the batch, and no pass is meant by the review that follows.
const batchUnrequiredNote = "\nThe checks of its batch are no longer required (the part that carried them left the work): the computer has NOT checked this batch, nothing passed."

// releaseUnrequiredHolds opens the review items that results wait for although their batch has no checks any more: the part of the
// role with the checks was stopped or failed for good, or the batch is gone. It is the release of a refusal of the owner, except
// that the review says that no check was made (batchUnrequiredNote) and no mark of the batch is written. It reads only the state, so
// the same state gives the same release whichever command made the batch lose its checks.
func (s State) releaseUnrequiredHolds(ref string, origin threadcore.Origin) (State, []Event) {
	var held []int
	for i, it := range s.Items {
		if it.ReviewHeld != "" && !s.batchHoldsReview(i) {
			held = append(held, i)
		}
	}
	if len(held) == 0 {
		return s, nil
	}
	next := s.clone()
	evs := releaseHeld(&next, held, ref, origin, batchUnrequiredNote)
	return next, evs
}

// releaseHeld lets go the holds of the items at the positions held; the review a result is released to carries note after its
// goal.
func releaseHeld(next *State, held []int, ref string, origin threadcore.Origin, note string) []Event {
	var evs []Event
	for _, xi := range held {
		reviewID := next.Items[xi].ReviewHeld
		next.Items[xi].ReviewHeld = ""
		ai := next.resultAttempt(next.Items[xi].ID)
		if next.Items[xi].State != ItemSubmitted || ai < 0 || next.itemIndex(reviewID) >= 0 {
			continue
		}
		if reviewer := next.reviewerOfAttempt(next.Attempts[ai]); reviewer != "" {
			evs = append(evs, requestReview(next, xi, reviewer, reviewID, ref, origin)...)
			next.Items[len(next.Items)-1].Goal += note
		}
	}
	return evs
}

// batchDetail is the detail of the signal: the outcome, the short form of the version, and what the computer said of the checks.
func batchDetail(cmd BatchCheckInput) string {
	out := cmd.Outcome
	if cmd.Outcome == BatchRefused {
		out = "refused (NOT CHECKED: a check may not run without the owner)"
	}
	if cmd.Digest != "" {
		out += " on version " + shortDigest(cmd.Digest)
	}
	if cmd.Detail != "" {
		out += ": " + cmd.Detail
	}
	return out
}
