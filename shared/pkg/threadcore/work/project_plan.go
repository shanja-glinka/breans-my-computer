package work

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A planner can group requests and order their execution. It cannot supply an
// identity, path, command to execute, permission, result or acceptance.
type projectRoute struct {
	Numbers  []int  `json:"numbers"`
	Title    string `json:"title"`
	Reason   string `json:"reason"`
	Priority int    `json:"priority,omitempty"`
	After    []int  `json:"after,omitempty"`
	Combine  int    `json:"combine,omitempty"`
	Recheck  int    `json:"recheck,omitempty"`
	Blocker  string `json:"blocker,omitempty"`
}

func projectError(format string, args ...any) error {
	return coded(ErrInvalidTransition, CodeDevelopmentPacket, format, args...)
}

func (p *Project) route(page *ProjectPage, evidence []string) error {
	if page.Planned || len(evidence) < 2 || evidence[0] != "route" {
		return projectError("organize this page once: route followed by one JSON string per group")
	}
	routed := make(map[int]bool, len(page.Numbers))
	for _, line := range evidence[1:] {
		var r projectRoute
		dec := json.NewDecoder(strings.NewReader(line))
		dec.DisallowUnknownFields()
		if dec.Decode(&r) != nil || dec.Decode(new(any)) != io.EOF || !p.validNumbers(r.Numbers, projectMaxGroup) ||
			strings.TrimSpace(r.Title) == "" || strings.TrimSpace(r.Reason) == "" || r.Priority < 0 || r.Priority > 3 ||
			strings.ContainsRune(r.Title+r.Reason, 0) {
			return projectError("a project group needs 1..%d numbers, title, reason, optional priority 0..3 and earlier group numbers in after", projectMaxGroup)
		}
		for _, n := range r.Numbers {
			if !slices.Contains(page.Numbers, n) || routed[n] {
				return projectError("request #%d is outside this page or already assigned", n)
			}
			routed[n] = true
		}
		for j, d := range r.After {
			if d < 1 || d > len(p.Groups) || slices.Contains(r.After[:j], d) {
				return projectError("invalid project dependency %d; use distinct earlier group numbers", d)
			}
		}
		if r.Recheck != 0 {
			if r.Recheck < 1 || r.Recheck > len(p.Groups) || r.Combine != 0 || r.Blocker != "" ||
				p.Groups[r.Recheck-1].VerifiedBy == "" || p.Groups[r.Recheck-1].Recheck != 0 {
				return projectError("recheck requires a previously verified implementation group")
			}
			if !slices.Contains(r.After, r.Recheck) {
				r.After = append(r.After, r.Recheck)
			}
		}
		if r.Combine != 0 {
			if r.Combine < 1 || r.Combine > len(p.Groups) || len(r.After) != 0 || r.Blocker != "" {
				return projectError("combine only with a pending group, without new dependencies or blockers")
			}
			g := &p.Groups[r.Combine-1]
			if g.Board != "" || g.Blocker != "" || g.checkOnly() || len(g.Numbers)+len(r.Numbers) > projectMaxGroup {
				return projectError("combine needs space in an undispatched group")
			}
			g.Numbers = append(g.Numbers, r.Numbers...)
			g.Priority = max(g.Priority, r.Priority)
			g.Reason += "\n" + r.Reason
			continue
		}
		if r.Blocker != "" && strings.TrimSpace(r.Blocker) == "" {
			return projectError("state the conflict to resolve")
		}
		p.Groups = append(p.Groups, ProjectGroup{Numbers: r.Numbers, Title: r.Title, Reason: r.Reason, Priority: r.Priority, After: r.After, Recheck: r.Recheck, Blocker: r.Blocker})
		if r.Blocker != "" {
			p.AlertVersion = p.Version + 1
		}
	}
	if len(routed) != len(page.Numbers) {
		return projectError("the plan covers %d of %d requests", len(routed), len(page.Numbers))
	}
	page.Planned = true
	p.Version++
	return nil
}

// projectProof keeps one observation per original requirement, even when a
// single implementation resolved several duplicates. The check of who issued
// and accepted the report is separate.
func projectProof(g ProjectGroup, evidence []string) bool {
	if len(evidence) < 2 || evidence[0] != "verified" {
		return false
	}
	observations := make(map[int]bool, len(g.Numbers))
	for _, line := range evidence[1:] {
		if !strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line[1:], " ")
		n, err := strconv.Atoi(key)
		if !found || err != nil || key != strconv.Itoa(n) || !slices.Contains(g.Numbers, n) || observations[n] || strings.TrimSpace(value) == "" {
			return false
		}
		observations[n] = true
	}
	return len(observations) == len(g.Numbers)
}

// A verifier cannot review their own earlier attempt, including a rejected
// attempt later replaced by a takeover. Filter before dispatch and recheck
// at acceptance, since a role can have several holders and an assignment can
// change between those two points.
func (s State) projectExcludedAuthors(verification Item) []string {
	j := s.Project.group(verification.ParentID)
	if j < 0 {
		return s.developmentReturnAuthors(verification)
	}
	group := s.Project.Groups[j]
	if group.checkOnly() {
		ii := s.projectOriginalVerifier(group)
		if ii < 0 {
			return nil
		}
		verification = s.Items[ii]
		if group.Recheck > 0 {
			group = s.Project.Groups[group.Recheck-1]
		}
		group.Board = verification.ParentID
	}
	if len(verification.After) == 0 {
		return nil
	}
	flow, dev := s.development()
	if dev {
		if verification.Role != flow.verify && verification.QueueRole != flow.verify {
			return nil
		}
	} else if i := s.itemIndex(group.Board); i < 0 || len(verification.After) != len(s.Items[i].DependsOn)-1 {
		return nil
	}
	return s.verificationAuthors(verification, group, flow, dev)
}

// verificationAuthors finds everyone who worked on the changes covered by the verification.
func (s State) verificationAuthors(verification Item, group ProjectGroup, flow developmentFlow, dev bool) []string {
	authored := make(map[string]bool)
	for _, part := range s.Items {
		if part.MergeOf != "" && (part.ParentID == group.Board || slices.Contains(group.Previous, part.ParentID)) {
			authored[part.ID] = true
			continue
		}
		if part.FixOf != "" && authored[part.ParentID] {
			authored[part.ID] = true
			continue
		}
		if part.ID == verification.ID || part.ParentID != group.Board && !slices.Contains(group.Previous, part.ParentID) || dev && part.Role != flow.build {
			continue
		}
		if !dev && s.Project.Boxes {
			// A custom boxed implementation has at least one author and a
			// verifier dependent on all authors. A one-part board only verifies.
			parent := s.itemIndex(part.ParentID)
			if len(part.After) != 0 || parent >= 0 && len(s.Items[parent].DependsOn) == 1 {
				continue
			}
		}
		authored[part.ID] = true
	}
	var authors []string
	for _, a := range s.Attempts {
		if authored[a.ItemID] && !slices.Contains(authors, a.ParticipantID) {
			authors = append(authors, a.ParticipantID)
		}
	}
	return authors
}

func (s State) projectAcceptance(board Item, g ProjectGroup) string {
	flow, dev := s.development()
	if !s.depsDone(board) {
		return ""
	}
	latest := -1
	for _, id := range board.DependsOn {
		i := s.itemIndex(id)
		if i < 0 || s.Items[i].State != ItemDone || !s.reviewClear(i) {
			return ""
		}
		a := s.standingAttempt(i)
		if a < 0 || s.Attempts[a].StaleConditions || s.Attempts[a].Result == nil {
			return ""
		}
		if !dev || s.Items[i].Role == flow.verify {
			if latest < 0 || s.Items[latest].AcceptedSeq < s.Items[i].AcceptedSeq {
				latest = i
			}
		}
	}
	if latest < 0 {
		return ""
	}
	verification := s.standingAttempt(latest)
	att := s.Attempts[verification]
	// This selects the completed independent verifier. The host checks a fresh
	// monitor receipt when applying the board report, so a newer successful
	// poll does not discard the verifier's independent findings.
	if !projectProof(g, att.Result.Evidence) || !att.Result.Delivery.SatisfiesMonitor(s.Project.Delivery, s.Project.DeliveryMonitor) ||
		att.ParticipantID == s.cooperator() || slices.Contains(s.projectExcludedAuthors(s.Items[latest]), att.ParticipantID) {
		return ""
	}
	if s.Project.needsIntegratedObservation(s.Project.group(board.ID)) && integratedObservation(att.Result.Evidence) == "" {
		return ""
	}
	// A team's author cannot be their own final acceptance, even across a
	// takeover. The final check must actually follow the most recent changes.
	if g.checkOnly() {
		if len(board.DependsOn) != 1 || att.ID == g.Reverify || g.Recheck > 0 && att.ID == s.Project.Groups[g.Recheck-1].VerifiedBy {
			return ""
		}
		return att.ID
	}
	checked := false
	for _, id := range board.DependsOn {
		i := s.itemIndex(id)
		if i == latest || dev && s.Items[i].Role != flow.build {
			continue
		}
		if s.Items[i].AcceptedSeq > s.Items[latest].AcceptedSeq || s.standingAttempt(i) >= verification ||
			s.Attempts[s.standingAttempt(i)].ParticipantID == att.ParticipantID {
			return ""
		}
		if !dev && !slices.Contains(s.Items[latest].After, id) {
			return ""
		}
		checked = checked || slices.Contains(s.Items[latest].After, id)
	}
	if !checked {
		return ""
	}
	return att.ID
}

func (s State) projectPartCheck(i int, cmd RecordResultInput) error {
	it := s.Items[i]
	if it.MergeOf != "" {
		return s.checkProjectMergeSubmission(it, cmd)
	}
	if s.Project == nil {
		return nil
	}
	group := s.Project.group(it.ParentID)
	if group < 0 {
		return nil
	}
	flow, dev := s.development()
	if dev && it.Role != flow.verify {
		return nil
	}
	if len(cmd.Evidence) > 0 && cmd.Evidence[0] == "verified" {
		if !projectProof(s.Project.Groups[group], cmd.Evidence) {
			return projectError("include a separate '#number observation' evidence string for every original request")
		}
		if s.Project.needsIntegratedObservation(group) && integratedObservation(cmd.Evidence) == "" {
			return projectError("verify the original scenario with all groups integrated and include 'integrated <observed result>' in evidence")
		}
		if !s.Project.AcceptsDeliveryProof(cmd.Delivery) {
			return projectError("missing computer confirmation of delivery through %s for this version; report blocked or request changes", s.Project.Delivery)
		}
		if pin := s.Project.Groups[group].DeliveryFollowup; pin != nil && (s.Resource == nil || cmd.Delivery == nil ||
			!pin.Matches(s.Project.ObservedRevision, s.Resource.Generation) || !strings.HasPrefix(pin.Revision, cmd.Delivery.Version+":")) {
			return projectError("the independent delivery follow-up belongs to a different checkout; report blocked")
		}
	}
	return nil
}

func (s *State) projectSubmit(ii int, cmd RecordResultInput) error {
	p := s.Project
	if p == nil {
		return nil
	}
	item := s.Items[ii]
	if cmd.ServiceAction != "" {
		if p.page(item.ID) >= 0 || p.group(item.ID) >= 0 || p.review(item.ID) >= 0 {
			return projectError("a service receipt cannot replace a project decision or delivery")
		}
		return nil
	}
	e := cmd.Evidence
	if j := p.page(item.ID); j >= 0 {
		page := &p.Pages[j]
		if item.AssigneeID == CooperatorID && page.Organizer == item.ID {
			if len(e) == 2 && e[0] == "blocked" && strings.TrimSpace(e[1]) != "" {
				page.Blocker = e[1]
				p.Version++
				p.AlertVersion = p.Version
				return nil
			}
			if s.projectAnalysisRequired(*page) {
				independent := false
				for _, id := range item.DependsOn {
					i := s.itemIndex(id)
					if i < 0 || s.Items[i].State != ItemDone || !s.projectAnalyst(s.Items[i].Role) {
						continue
					}
					ai := s.standingAttempt(i)
					if ai >= 0 && !s.Attempts[ai].StaleConditions && s.Attempts[ai].Result != nil && s.Attempts[ai].ParticipantID != item.AssigneeID {
						independent = true
					}
				}
				if !independent {
					return projectError("this intake spans multiple groups; delegate to a read-only analysis role and accept the independent findings before routing")
				}
			}
			return p.route(page, e)
		}
		if page.Organizer == "" {
			return projectError("hand the incoming requests to the cooperator before reporting")
		}
	}
	if j := p.group(item.ID); j >= 0 {
		if item.AssigneeID != CooperatorID {
			return projectError("the cooperator reports this project group")
		}
		group := &p.Groups[j]
		if len(e) == 2 && e[0] == "blocked" && strings.TrimSpace(e[1]) != "" {
			if group.Blocker != staleDeliveryFollowupBlocker {
				group.Blocker = e[1]
			}
			p.AlertVersion = p.Version + 1
		} else {
			verification := s.projectAcceptance(item, *group)
			if verification == "" {
				return projectError("independent accepted evidence is required for every request, or submit blocked with a reason")
			}
			group.VerifiedBy = verification
			if p.Boxes {
				if cmd.ProjectVersion == nil || !cmd.ProjectVersion.Current || cmd.ProjectVersion.ProofID != verification || cmd.ProjectVersion.Revision == "" {
					return projectError("the current integrated version must be observed before acceptance")
				}
				if pin := group.DeliveryFollowup; pin != nil && (s.Resource == nil || cmd.ProjectVersion.Revision != p.ObservedRevision || !pin.Matches(cmd.ProjectVersion.Revision, s.Resource.Generation)) {
					return projectError("the current checkout differs from the independent delivery follow-up")
				}
				group.DeliveryFollowup = nil
				group.CheckedRevision = cmd.ProjectVersion.Revision
				p.ObservedRevision, p.CompositionPending = group.CheckedRevision, false
				proof := cmd.ProjectVersion.ConfirmedDelivery
				if proof == nil {
					proof = s.Attempts[s.attemptIndexByID(verification)].Result.Delivery
				}
				p.recordAcceptedDelivery(proof)
				p.alignVerifiedGroups(j, group.CheckedRevision)
			}
		}
		p.Version++
	}
	if j := p.review(item.ID); j >= 0 {
		if item.AssigneeID != s.Work.RepresentativeID {
			return projectError("only the coordinator handles a project review")
		}
		return s.projectDecision(p.Reviews[j], cmd)
	}
	return nil
}

func (s *State) projectDecision(review ProjectReview, cmd RecordResultInput) error {
	e := cmd.Evidence
	p := s.Project
	if review.Cause == projectDeliveryFailure {
		return s.decideProjectDelivery(review, cmd)
	}
	if p.deliveryFailed() && (review.Cause == "owner:status" || review.Cause == "progress" || review.Cause == "remainder" || review.Cause == "final") &&
		len(e) > 0 && e[0] != "report" {
		return projectError("a cached delivery receipt is historical; report the unconfirmed current delivery")
	}
	if review.RecoveryOf != "" && (len(e) == 0 || e[0] != "report") {
		return projectError("a replacement for an unconfirmed report can only report current facts")
	}
	if review.StatusChanged && len(e) > 0 && e[0] != "report" {
		return projectError("a status request only reports facts")
	}
	if len(e) > 0 && e[0] == "routine" {
		if len(e) != 1 || p.Quiet || p.Paused || p.Finalized || p.Draining || p.Remainder || review.Version != p.Version ||
			p.AlertVersion > p.NotifiedVersion || p.NoticeFailure != "" ||
			review.Cause != "periodic" && review.Cause != "progress" || s.projectIntegrationCitation(review) != "" {
			return projectError("routine is only for an optional progress update with no outstanding decision")
		}
		return nil
	}
	if len(e) == 0 || e[0] == "report" {
		if proof := s.projectCitation(review); proof != "" && !slices.Contains(e, proof) {
			return projectError("cite the exact independent observation in report evidence as a separate string after report")
		}
		if proof := s.projectIntegrationCitation(review); proof != "" && !slices.Contains(e, proof) {
			return projectError("cite the exact integrated observation in report evidence")
		}
		if (review.Cause == "final" || review.Cause == "owner:finish" && len(p.Needs) == 0) && review.Version == p.Version && !p.Continuous {
			p.Finalized = true
		}
		if review.Cause == "remainder" && review.Version == p.Version && !p.Continuous {
			p.Remainder = true
		}
		return nil
	}
	if e[0] == "quiet" {
		if review.Cause != "periodic" {
			return projectError("only an optional periodic review may end silently")
		}
		return nil
	}
	mustConclude := review.Cause == "remainder" && (p.Draining || e[0] != "replan" && e[0] != "revisit")
	if p.Paused || p.Finalized || p.Remainder || review.Version != p.Version || review.Cause == "final" || mustConclude || review.Cause == "owner:discuss" || review.Cause == "owner:goal" || review.Cause == "owner:quiet" || review.Cause == "owner:notify" {
		return projectError("the project has changed or finished; report current facts")
	}
	switch e[0] {
	case "pivot", "initiative":
		if p.Draining || len(e) < 3 || strings.TrimSpace(e[1]) == "" || strings.TrimSpace(e[2]) == "" || (e[0] == "initiative" || len(e) > 3) && !p.Continuous {
			return projectError("supply reason and new work; autonomous initiatives require continuous mode")
		}
		for _, text := range e[2:] {
			if strings.TrimSpace(text) == "" {
				return projectError("empty initiative")
			}
		}
		tasks := e[2:]
		if e[0] == "pivot" {
			p.Goal = e[2]
			p.Directions = append(p.Directions, ProjectDirection{Goal: e[2], Reason: e[1], Author: s.Work.RepresentativeID, Seq: s.NextSeq})
			if len(e) > 3 || !p.Continuous {
				tasks = e[3:]
			}
		}
		if len(tasks) > 0 {
			// A repeated suggestion must not create another autonomous cycle.
			// Owner requests retain their own numbers, including duplicates.
			canonical := func(text string) string { return strings.ToLower(strings.Join(strings.Fields(text), " ")) }
			known := make(map[string]bool, len(p.Needs)+len(tasks))
			for _, need := range p.Needs {
				known[canonical(need.Text)] = true
			}
			for _, task := range tasks {
				key := canonical(task)
				if known[key] {
					return projectError("this work was already requested; report it, change the approach or propose a distinct check")
				}
				known[key] = true
			}
			start := len(p.Pages)
			p.addNeeds(review.ItemID, s.Work.RepresentativeID, "", tasks)
			for i := start; i < len(p.Pages); i++ {
				p.Pages[i].Scope = e[1]
			}
		}
	case "revisit":
		if len(e) != 3 || strings.TrimSpace(e[2]) == "" {
			return projectError("revisit requires blocked page number and a changed approach")
		}
		page, err := strconv.Atoi(e[1])
		if err != nil || page < 1 || page > len(p.Pages) || !s.retryProjectPage(page-1, e[2]) {
			return projectError("only a settled, blocked page with known effects can be reconsidered")
		}
	case "move":
		if len(e) != 5 || strings.TrimSpace(e[4]) == "" {
			return projectError("move requires request, source group, destination group and rationale")
		}
		n, nerr := strconv.Atoi(e[1])
		from, ferr := strconv.Atoi(e[2])
		to, terr := strconv.Atoi(e[3])
		if nerr != nil || ferr != nil || terr != nil || from == to || min(from, to) < 1 || max(from, to) > len(p.Groups) {
			return projectError("invalid request or groups")
		}
		a, b := &p.Groups[from-1], &p.Groups[to-1]
		if a.Board != "" || b.Board != "" || a.Blocker != "" || b.Blocker != "" || a.Recheck != b.Recheck || len(a.Numbers) <= 1 || len(b.Numbers) >= projectMaxGroup || !slices.Contains(a.Numbers, n) || !slices.Equal(a.After, b.After) {
			return projectError("move needs pending groups with the same prerequisites and a remaining request")
		}
		a.Numbers = slices.DeleteFunc(a.Numbers, func(id int) bool { return n == id })
		b.Numbers = append(b.Numbers, n)
		b.Reason += "\n" + e[4]
	case "replan":
		if len(e) != 4 || strings.TrimSpace(e[3]) == "" || !utf8.ValidString(e[3]) ||
			len(e[3]) > MaxEvidenceBytes || strings.ContainsRune(e[3], 0) {
			return projectError("replan requires group, priority and rationale")
		}
		group, err := strconv.Atoi(e[1])
		priority, perr := strconv.Atoi(e[2])
		if err != nil || perr != nil || priority < 0 || priority > 3 || group < 1 || group > len(p.Groups) {
			return projectError("invalid group or priority")
		}
		g := &p.Groups[group-1]
		if g.VerifiedBy != "" || g.Board != "" && g.Blocker == "" {
			return projectError("replan pending or explicitly blocked work only")
		}
		if g.Blocker != "" {
			if g.DeliveryFollowup != nil {
				return projectError("the independent delivery follow-up is already recorded; report its outcome and reconcile any unknown effect")
			}
			if len(g.Previous)-g.Revalidations >= maxDevelopmentReturns || g.VersionChanges > maxDevelopmentReturns || g.Board != "" && !s.safeProjectRetry(g.Board) {
				return projectError("repeated or uncertain outcome needs an owner decision")
			}
			if g.Board != "" {
				g.Previous = append(g.Previous, g.Board)
			}
			g.Board = ""
			g.Blocker = ""
			g.Recheck = 0
			g.Reverify = ""
		}
		g.Priority = priority
		g.Reason = e[3]
	default:
		return projectError("use report, quiet, replan, initiative or pivot")
	}
	p.Version++
	return nil
}

func (s State) safeProjectRetry(board string) bool {
	i := s.itemIndex(board)
	if i < 0 || !slices.Contains([]ItemState{ItemSubmitted, ItemDone, ItemStopped, ItemFailed}, s.Items[i].State) {
		return false
	}
	for j, it := range s.Items {
		if it.State == ItemFailed && it.FailureReason == "worker_unavailable" && s.assignmentRoot(j) == i && !s.projectHasAlternative(it) {
			return false
		}
		if j != i && (openItem(it) && it.State != ItemSubmitted || it.State == ItemStopping) && s.assignmentRoot(j) == i {
			return false
		}
	}
	for _, a := range s.Attempts {
		item := s.itemIndex(a.ItemID)
		if item >= 0 && s.Items[s.assignmentRoot(item)].ID == board && (a.Outcome == OutcomeUnknownEffect || a.Outcome == OutcomeOpen) {
			return false
		}
	}
	return true
}

func (s State) retryProjectPage(i int, why string) bool {
	page := &s.Project.Pages[i]
	if page.Blocker == "" || page.Planned || len(page.Previous) >= maxDevelopmentReturns || !s.safeProjectRetry(page.Root) {
		return false
	}
	page.Previous = append(page.Previous, page.Root)
	page.Root, page.Organizer, page.Blocker = "", "", ""
	page.Scope += "\n" + why
	return true
}

func (s State) resumeProject() {
	s.Project.clearFailedHolders()
	for i, page := range s.Project.Pages {
		if j := s.itemIndex(page.Root); j >= 0 && s.Items[j].State == ItemStopped {
			s.retryProjectPage(i, "Возобновлено владельцем. Сверить предыдущую попытку перед продолжением.")
		}
	}
	for j := range s.Project.Groups {
		g := &s.Project.Groups[j]
		if g.VersionChanges > maxDevelopmentReturns {
			g.Blocker, g.VersionChanges = "", 0
		}
		if i := s.itemIndex(g.Board); i >= 0 && s.Items[i].State == ItemStopped && s.safeProjectRetry(g.Board) && g.VerifiedBy == "" {
			g.Previous = append(g.Previous, g.Board)
			g.Board, g.Blocker = "", ""
			g.Reason += "\nВозобновлено владельцем. Сначала проверить результат предыдущей попытки."
		}
	}
}

func (p *Project) groupGoal(number int) string {
	g := p.Groups[number-1]
	var b strings.Builder
	fmt.Fprintf(&b, "Блок %d. %s\nОснование: %s\n", number, g.Title, g.Reason)
	if g.Recheck != 0 {
		fmt.Fprintf(&b, "Повторно проверить результат блока %d по новым условиям, без повторного исполнения.\n", g.Recheck)
	}
	for _, page := range p.Pages {
		if page.Scope != "" && slices.ContainsFunc(page.Numbers, func(n int) bool { return slices.Contains(g.Numbers, n) }) {
			fmt.Fprintf(&b, "Условия %v: %s\n", page.Numbers, page.Scope)
		}
	}
	for _, n := range g.Numbers {
		need := p.Needs[n-1]
		fmt.Fprintf(&b, "#%d [%s, %s] %s\n", n, frameToken(need.Origin), frameToken(need.Source), need.Text)
	}
	return b.String()
}
