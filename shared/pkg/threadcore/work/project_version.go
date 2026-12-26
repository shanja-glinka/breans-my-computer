package work

import (
	"slices"
	"strings"
)

// ProjectVersionCheck comes from the host, never from a participant's action.
// The proof ID prevents a check outside the transaction validating a different
// observation that happened to become current before commit.
type ProjectVersionCheck struct {
	ProofID             string
	Current             bool
	Revision            string
	Delivery            *ProjectDeliveryCheck
	DeliveryObservedMs  int64
	ConfirmedDelivery   *ProjectDeliveryProof
	DeliveryUnconfirmed bool
}

func (g ProjectGroup) checkOnly() bool { return g.Recheck != 0 || g.Reverify != "" }

func (p *Project) proofCurrent(g ProjectGroup) bool {
	return g.VerifiedBy != "" && (!p.Boxes || !p.CompositionPending && !p.deliveryFailed() && g.CheckedRevision != "" && g.CheckedRevision == p.ObservedRevision)
}

func (s State) beginProjectComposition(it Item) {
	p := s.Project
	if p != nil && !p.CompositionPending && s.ProjectComposes(it.ID) {
		p.CompositionPending = true
		p.Version++
	}
}

// ProjectComposes is true only for the verifier that integrates a new
// implementation. A recheck observes the current checkout even if the owner
// has removed an old implementation from its history.
func (s State) ProjectComposes(itemID string) bool {
	if _, integrated := s.ProjectBox(itemID); !integrated {
		return false
	}
	i := s.itemIndex(itemID)
	if i < 0 || s.Items[i].ReviewOf != "" || s.Items[i].MergeOf != "" {
		return false
	}
	g := s.Project.group(s.Items[s.rootIndex(i)].ParentID)
	return g >= 0 && !s.Project.Groups[g].checkOnly()
}

// Each boxed group is accepted on its integrated checkout. When several
// groups have converged, require one more observation about their behaviour
// together, on the same host-pinned revision as the last group.
func (p *Project) needsIntegratedObservation(group int) bool {
	if !p.Boxes || len(p.Groups) < 2 {
		return false
	}
	for _, page := range p.Pages {
		if !page.Planned {
			return false
		}
	}
	for i, g := range p.Groups {
		if i != group && g.VerifiedBy == "" {
			return false
		}
	}
	return true
}

func integratedObservation(evidence []string) string {
	for _, line := range evidence {
		if observation, ok := strings.CutPrefix(line, "integrated "); ok && strings.TrimSpace(observation) != "" {
			return line
		}
	}
	return ""
}

func (s State) projectIntegrationCitation(review ProjectReview) string {
	if review.Cause != "final" && review.Cause != "progress" {
		return ""
	}
	group, ai := s.projectReportProof(review.ItemID)
	if ai < 0 || !s.Project.needsIntegratedObservation(group) || s.Attempts[ai].Result == nil {
		return ""
	}
	return integratedObservation(s.Attempts[ai].Result.Evidence)
}

func (s State) projectOriginalVerifier(g ProjectGroup) int {
	if g.Recheck > 0 {
		g = s.Project.Groups[g.Recheck-1]
	}
	id := g.Reverify
	if id == "" {
		id = g.VerifiedBy
	}
	a := s.attemptIndexByID(id)
	if a >= 0 {
		if i := s.itemIndex(s.Attempts[a].ItemID); i >= 0 {
			return s.rootIndex(i)
		}
	}
	return -1
}

// ProjectReportProof identifies the independent check whose workspace must
// still match before this report is prepared and again before it is recorded.
func (s State) ProjectReportProof(itemID string) (attemptID, verifierItem string) {
	group, index := s.projectReportProof(itemID)
	if group < 0 || index < 0 {
		return "", ""
	}
	return s.Attempts[index].ID, s.Attempts[index].ItemID
}

func (s State) projectReportProof(itemID string) (group, attempt int) {
	p := s.Project
	if p == nil || !p.Boxes {
		return -1, -1
	}
	if j := p.group(itemID); j >= 0 {
		if ii := s.itemIndex(itemID); ii >= 0 {
			if id := s.projectAcceptance(s.Items[ii], p.Groups[j]); id != "" {
				return j, s.attemptIndexByID(id)
			}
		}
		return -1, -1
	}
	j := p.review(itemID)
	if j < 0 || p.Reviews[j].Version != p.Version || p.Reviews[j].StatusChanged ||
		p.deliveryFailed() || !slices.Contains([]string{"final", "progress", "remainder", "owner:status"}, p.Reviews[j].Cause) {
		return -1, -1
	}
	// A running board can still change its checkout. Its progress digest
	// distinguishes tentative checks. Closing a partial run must also test
	// the last successful revision, even if a different board was blocked.
	if p.Reviews[j].Cause == "progress" {
		if next, active, _ := p.pendingGroups(); active > 0 || next >= 0 {
			return -1, -1
		}
	}
	group, attempt = -1, -1
	for i, g := range p.Groups {
		if review := p.Reviews[j]; review.Cause == "owner:status" && (!p.proofCurrent(g) || review.Number != 0 && !slices.Contains(g.Numbers, review.Number)) {
			continue
		}
		if g.VerifiedBy == "" {
			continue
		}
		if ai := s.attemptIndexByID(g.VerifiedBy); ai > attempt {
			group, attempt = i, ai
		}
	}
	return group, attempt
}

func (s State) recheckProjectBeforeReport(ii int, cmd RecordResultInput) (bool, error) {
	if s.Project == nil || cmd.ServiceAction != "" {
		return false, nil
	}
	status := false
	if j := s.Project.review(s.Items[ii].ID); j >= 0 {
		review := s.Project.Reviews[j]
		if review.Cause == projectDeliveryFailure {
			if !s.Project.deliveryReviewCurrent(review) || review.Version != s.Project.Version {
				return true, nil
			}
			if cmd.DeliveryReviewWatermark != "" && cmd.DeliveryReviewWatermark != s.Project.DeliveryReviewWatermark() {
				return true, nil
			}
			basis, ok := s.ProjectDeliveryBasis()
			if !ok || cmd.DeliveryReviewBasis == nil || basis != *cmd.DeliveryReviewBasis {
				s.Project.invalidateDeliveryReview(review, cmd.DeliveryReviewWatermark)
				return true, nil
			}
			return false, nil
		}
		status = review.Cause == "owner:status" && !review.StatusChanged
		if (review.Cause == "final" || review.Cause == "remainder" || review.Cause == "progress" || status) && review.Version != s.Project.Version {
			// A new input arrived after the final report was scheduled.
			return true, nil
		}
	}
	if !s.Project.Boxes {
		return false, nil
	}
	if len(cmd.Evidence) > 0 && cmd.Evidence[0] == "blocked" && s.Project.group(s.Items[ii].ID) >= 0 {
		return false, nil
	}
	if g := s.Project.group(s.Items[ii].ID); g >= 0 && s.Project.Groups[g].Blocker == staleDeliveryFollowupBlocker {
		return true, nil
	}
	group, ai := s.projectReportProof(s.Items[ii].ID)
	if ai < 0 {
		return false, nil
	}
	if cmd.ProjectVersion == nil || cmd.ProjectVersion.ProofID != s.Attempts[ai].ID {
		return false, projectError("missing current host observation for the accepted integrated version")
	}
	if g := s.Project.group(s.Items[ii].ID); g >= 0 {
		if pin := s.Project.Groups[g].DeliveryFollowup; pin != nil && (!cmd.ProjectVersion.Current ||
			s.Resource == nil || cmd.ProjectVersion.Revision != s.Project.ObservedRevision || !pin.Matches(cmd.ProjectVersion.Revision, s.Resource.Generation)) {
			s.Project.blockStaleDeliveryFollowup(g)
			return true, nil
		}
	}
	if cmd.ProjectVersion.DeliveryUnconfirmed {
		p := s.Project
		if j := p.review(s.Items[ii].ID); j >= 0 {
			review := p.Reviews[j]
			if !p.deliveryFailed() && !strings.HasPrefix(review.Cause, "owner:") && cmd.ProjectVersion.DeliveryObservedMs > 0 {
				p.deferProjectNotice(review, cmd.ProjectVersion.DeliveryObservedMs)
			}
			return true, nil
		}
		return false, projectError("the current monitor did not confirm delivery; report blocked")
	}
	if proof := cmd.ProjectVersion.ConfirmedDelivery; proof != nil && !s.Project.AcceptsDeliveryProof(proof) {
		// The receipt was superseded while the host was preparing the
		// terminal transition. Keep the report internal and leave the ledger.
		return true, nil
	}
	if cmd.ProjectVersion.Current && (!status || s.Project.Groups[group].CheckedRevision == cmd.ProjectVersion.Revision) {
		if cmd.ProjectVersion.Revision == "" {
			return false, projectError("the host must identify the verified checkout")
		}
		p := s.Project
		if status {
			return false, nil // never align other in-flight boards on a status read
		}
		if p.review(s.Items[ii].ID) >= 0 {
			changed := p.CompositionPending || p.ObservedRevision != cmd.ProjectVersion.Revision
			p.ObservedRevision, p.CompositionPending = cmd.ProjectVersion.Revision, false
			for i := range p.Groups {
				g := &p.Groups[i]
				if g.VerifiedBy == "" {
					continue
				}
				if !p.proofCurrent(*g) {
					g.reopenForCheck(g.VerifiedBy, false)
					changed = true
				}
			}
			if changed {
				// Generate the message from the confirmed counts and citations.
				p.Version++
				return true, nil
			}
			for i := range p.Groups {
				if p.Groups[i].VerifiedBy != "" {
					p.Groups[i].VersionChanges = 0
				}
			}
		}
		return false, nil
	}
	p := s.Project
	p.Version++
	p.AlertVersion = p.Version
	p.Finalized, p.Remainder = false, false
	p.ObservedRevision, p.CompositionPending = "", false
	// An unobserved edit may affect any earlier requirement. With no trusted
	// dependency map for the edit, old proofs are historical, never current.
	for i := range p.Groups {
		g := &p.Groups[i]
		if i == group {
			g.reopenForCheck(s.Attempts[ai].ID, true)
		} else if g.VerifiedBy != "" {
			g.reopenForCheck(g.VerifiedBy, true)
		}
	}
	return true, nil
}

func (g *ProjectGroup) reopenForCheck(proof string, unexpected bool) {
	if !g.checkOnly() {
		g.Reverify = proof
	}
	g.VerifiedBy, g.CheckedRevision = "", ""
	g.Previous = append(g.Previous, g.Board)
	g.Revalidations++
	g.Board = ""
	if unexpected {
		g.VersionChanges++
		if g.VersionChanges > maxDevelopmentReturns {
			g.Blocker = "Integrated version repeatedly changed before reporting. Confirm the intended checkout and resume the project."
		}
	}
}

// Wait for all integration work before checking earlier requirements again.
// This needs one sweep, not a full retest after each individual composition.
func (p *Project) alignVerifiedGroups(last int, revision string) {
	if !p.needsIntegratedObservation(last) {
		return
	}
	for i := range p.Groups {
		g := &p.Groups[i]
		if g.CheckedRevision != revision {
			g.reopenForCheck(g.VerifiedBy, false)
		}
	}
}
