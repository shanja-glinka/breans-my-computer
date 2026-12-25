package work

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Project phases are fixed by the local kernel. Human text never selects the
// action protocol for another participant, even when it quotes a header.
const (
	projectReceipt        = "receipt"
	projectOrganizer      = "organize"
	projectAdvisor        = "analysis"
	projectDelivery       = "delivery"
	projectRecheck        = "recheck"
	projectStrategy       = "strategy"
	projectAcceptanceTurn = "acceptance"
)

// ProjectPhase reads only the first kernel-generated section. Quoted user
// text in a goal, signal, file or result cannot select a project protocol.
// This selects fixed advice, never grants or service identities.
func ProjectPhase(snapshot string) string {
	body, ok := strings.CutPrefix(snapshot, contextIdentifierHint+"\n\n## Project phase ")
	if !ok {
		return ""
	}
	phase, _, ok := strings.Cut(body, "\n")
	if ok {
		switch phase {
		case projectReceipt, projectOrganizer, projectAdvisor, projectDelivery, projectRecheck, projectStrategy, projectAcceptanceTurn:
			return phase
		}
	}
	return ""
}

const projectNoticePrefix = "Read-only project notice.\n"

func (r ProjectReview) noticeOnly() bool {
	return r.RecoveryOf != "" || r.StatusChanged || r.Cause == projectDeliveryFailure
}

// ProjectNoticeOnly lets the host reduce the capabilities of a recovery
// turn. Only a fixed prefix in the first kernel-generated section counts.
func ProjectNoticeOnly(snapshot string) bool {
	return strings.HasPrefix(snapshot, contextIdentifierHint+"\n\n## Project phase strategy\n"+projectNoticePrefix)
}

// ProjectNoticeAttempt is the local authority for operations in a notice
// turn. It does not depend on the prompt supplied to the provider.
func (s State) ProjectNoticeAttempt(executionID string) bool {
	if s.Project == nil {
		return false
	}
	a := s.attemptIndex(executionID)
	if a < 0 {
		return false
	}
	j := s.Project.review(s.Attempts[a].ItemID)
	return j >= 0 && s.Project.Reviews[j].noticeOnly()
}

func (s State) projectPhase(i int) string {
	p := s.Project
	if p == nil {
		return ""
	}
	it := s.Items[i]
	if it.serving() && len(s.projectAcceptable(it.AssigneeID)) > 0 {
		return projectAcceptanceTurn
	}
	if p.review(it.ID) >= 0 && it.AssigneeID == s.Work.RepresentativeID {
		return projectStrategy
	}
	if page := p.page(it.ID); page >= 0 {
		if it.AssigneeID == CooperatorID && it.ID == p.Pages[page].Organizer {
			return projectOrganizer
		}
		if it.AssigneeID == s.Work.RepresentativeID {
			return projectReceipt
		}
	}
	root := s.Items[s.assignmentRoot(i)]
	if j := p.group(root.ID); j >= 0 {
		if p.Groups[j].checkOnly() {
			return projectRecheck
		}
		return projectDelivery
	}
	if p.page(root.ID) >= 0 {
		return projectAdvisor
	}
	return ""
}

func (s State) projectAcceptable(who string) []int {
	if s.Project == nil {
		return nil
	}
	pending := s.awaitingAcceptance(who)
	return slices.DeleteFunc(pending, func(i int) bool {
		root := s.Items[s.assignmentRoot(i)].ID
		return s.Project.page(root) < 0 && s.Project.group(root) < 0
	})
}

// A goal often ends with the acceptance criteria and explicit limits.
// Preserve both ends for very long inputs, with an exact owner source.
func projectGoalPreview(text string, limit int) (string, bool) {
	if len(text) <= limit {
		return text, false
	}
	head, _ := clipText(text, limit/2)
	tail := len(text) - limit/2
	for tail < len(text) && !utf8.RuneStart(text[tail]) {
		tail++
	}
	return head + " […] " + text[tail:], true
}

func (s State) projectDirectionContext(out *strings.Builder, canRead bool) {
	p := s.Project
	current, owner := ProjectDirection{Goal: p.Goal}, ProjectDirection{}
	if n := len(p.Directions); n > 0 {
		current = p.Directions[n-1]
		for i := range slices.Backward(p.Directions) {
			if d := p.Directions[i]; d.Author == s.Work.OwnerID {
				owner = d
				break
			}
		}
	}
	write := func(name string, d ProjectDirection, budget int) {
		preview, cut := projectGoalPreview(d.Goal, budget)
		fmt.Fprintf(out, "%s=%q\n", name, preview)
		if canRead && d.OwnerMessageID != "" {
			fmt.Fprintf(out, "Owner direction source: read_source human_message id=%q. ", d.OwnerMessageID)
			if cut {
				out.WriteString("Only the beginning and end are shown. Read the full source across all pages before acting.")
			}
			out.WriteByte('\n')
		}
	}
	if owner.Goal != "" && owner.Goal != current.Goal {
		write("goal", current, 2048)
		write("Owner direction before autonomous changes (retain constraints)", owner, 3072)
	} else {
		write("goal", current, 4096)
	}
}

func (s State) closedProjectExchangeGuide() string {
	p := s.Project
	if p == nil || !p.Boxes || !p.Finalized || !s.Work.Exchange || !slices.ContainsFunc(s.Exchanges, func(e Exchange) bool {
		return !e.Out && e.Kind == ExchangeRequest && e.State == ExchangeReceived
	}) {
		return ""
	}
	var out strings.Builder
	out.WriteString("\nAn authorized Work asked about this completed project. You can answer a concrete question from the accepted result with message_work kind result and replyToExchange. The accepted version is historical evidence. Leave the project closed.")
	seen := 0
	for i, g := range slices.Backward(p.Groups) {
		if !p.proofCurrent(g) || g.CheckedRevision == "" {
			continue
		}
		fmt.Fprintf(&out, "\nAccepted group %d, original requests %v, accepted revision %s. Read result evidence with work_read read_source, source_kind=result, source_id=%s.",
			i+1, g.Numbers, frameToken(g.CheckedRevision), frameToken(g.VerifiedBy))
		seen++
		if seen == 4 {
			break
		}
	}
	return out.String()
}

func (s State) projectContext(c *contextBuilder, i int) string {
	phase := s.projectPhase(i)
	if phase == "" {
		return ""
	}
	p := s.Project
	it := s.Items[i]
	var summary strings.Builder
	if j := p.review(it.ID); j >= 0 && p.Reviews[j].noticeOnly() {
		summary.WriteString(projectNoticePrefix)
	}
	fmt.Fprintf(&summary, "version=%d continuous=%t stopped=%t taskBoxes=%t\n", p.Version, p.Continuous, p.Paused, p.Boxes)
	if phase != projectStrategy && phase != projectAcceptanceTurn {
		root := s.Items[s.assignmentRoot(i)]
		if len(root.Goal) > contextParentCap {
			fmt.Fprintf(&summary, "Batch conditions may exceed this summary. Before acting read_source item_goal id=%q with work_read, through the final page. The full batch constraints also apply to implementation and independent acceptance.\n", root.ID)
		}
	}
	s.projectDirectionContext(&summary, phase == projectStrategy || it.AssigneeID == CooperatorID)
	fmt.Fprintf(&summary, "draining=%t quietUpdates=%t final=%t closedWithRemainder=%t\n", p.Draining, p.Quiet, p.Finalized, p.Remainder)
	if p.noticeHeld() {
		fmt.Fprintf(&summary, "The project coordinator exhausted %d full review attempts. Automatic messages are on hold. Report %q remains outstanding. Tell the owner this successful manual contact resumes automatic messages.\n", p.NoticeFailures, p.NoticeFailure)
	} else if p.NoticeRetryMs > 0 {
		fmt.Fprintf(&summary, "Undelivered report %q failed %d times. Next attempt at ms=%d. Address this outstanding issue, even in quiet mode.\n", p.NoticeFailure, p.NoticeFailures, p.NoticeRetryMs)
	}
	if phase == projectDelivery || phase == projectRecheck {
		group := p.group(s.Items[s.assignmentRoot(i)].ID)
		if p.needsIntegratedObservation(group) {
			summary.WriteString("This is the last group on the integrated checkout. The verifier must run the full original scenario across groups on this revision and append one 'integrated <observed outcome>' evidence string after the numbered checks. If the combined scenario fails, return the actual defect.\n")
		}
	}
	if p.Delivery != "" {
		fmt.Fprintf(&summary, "Required external milestone=%s. Only a fresh signed receipt from the pinned monitor can confirm the exact integrated commit at the authorized destination. A target grants no tool or publication permission.\n", p.Delivery)
	} else {
		summary.WriteString("Local acceptance only. No external delivery is implied.\n")
	}
	switch phase {
	case projectAcceptanceTurn:
		for _, j := range s.projectAcceptable(s.Items[i].AssigneeID) {
			part := s.Items[j]
			fmt.Fprintf(&summary, "Pending delegated result itemId=%s author=%s parent=%s\n", frameToken(part.ID), frameToken(part.AssigneeID), frameToken(part.ParentID))
		}
	case projectReceipt:
		page := p.Pages[p.page(it.ID)]
		if page.Organizer == "" {
			fmt.Fprintf(&summary, "Hand over this page once: delegate a single part to assigneeId %s with all conditions, no role. The intake is not execution.", CooperatorID)
		} else {
			fmt.Fprintf(&summary, "Organizer %s. Planned=%t issue=%q. Report intake and next steps, not completion.", frameToken(page.Organizer), page.Planned, page.Blocker)
		}
	case projectOrganizer:
		summary.WriteString("If an earlier accepted implementation may cover new conditions, set recheck to its group number to independently test the current result before any more work. Never count the earlier proof for a new condition.\n")
		page := p.Pages[p.page(it.ID)]
		fmt.Fprintf(&summary, "Organize exactly %v. Next group number %d. Analysis roles: ", page.Numbers, len(p.Groups)+1)
		for _, role := range s.Work.Roles {
			if s.projectAnalyst(role.Key) {
				summary.WriteString(frameToken(role.Key) + " ")
			}
		}
		fmt.Fprintf(&summary, "\nIndependent analysis required before routing=%t. Delegated analysis items=%v.\nCurrent page:\n%s\n", s.projectAnalysisRequired(page), s.Items[i].DependsOn, p.pageGoal(page))
		summary.WriteString(s.relatedGroups(page))
	case projectStrategy:
		review := p.Reviews[p.review(it.ID)]
		fmt.Fprintf(&summary, "Reason=%q. Review version=%d at ms=%d. Check data currency before any decision.\n", review.Cause, review.Version, review.OpenedMs)
		if review.StatusChanged {
			fmt.Fprintf(&summary, "The project changed while checking the requested status (number %d, 0 means the whole project). Inform the owner that the prior observation could no longer be confirmed. Report only this fact and the necessary next check. Do not claim completion or repeat an old proof. The project stays stopped if paused.\n", review.Number)
			break
		}
		if review.RecoveryOf != "" {
			fmt.Fprintf(&summary, "Delivery of the previous review %q was not confirmed. Tell the owner. This is a separate read-only review of the current facts. Only report, never repeat the lost action or claim it was delivered.\n", frameToken(review.RecoveryOf))
		} else if review.Cause == "remainder" && !p.Draining {
			summary.WriteString("Finite project with no other runnable work. If a distinct safe recovery is available for a blocked item within its remaining budget, use replan or revisit. Otherwise report the verified scope, blocked requests, reason, responsible party and next step. This report closes the current run with a remainder.\n")
		}
		if p.deliveryFailed() {
			if review.Cause == projectDeliveryFailure {
				fmt.Fprintln(&summary, p.DeliveryWatch.Failure.failureDescription())
			} else {
				fmt.Fprintln(&summary, "Historical monitor receipt:", p.DeliveryWatch.Failure.failureDescription())
				summary.WriteString("This cached receipt provides no current delivery observation. Report delivery as unconfirmed, with only the recorded commit and time for any historical finding. Do not infer this checkout or its delivery status from the receipt.\n")
			}
		}
		if review.Cause == projectDeliveryFailure {
			fmt.Fprintf(&summary, "Submit evidence [\"report\", %q] and cite this receipt in your visible answer. State the affected milestone and observed result, without inferring the root cause.\n", review.DeliveryFailure)
			if i := s.projectDeliveryFollowup(review); i >= 0 {
				fmt.Fprintf(&summary, "This report schedules one independent check through the cooperator for group %d on the already integrated checkout. Explain why this read-only check is needed. It has not yet verified the result.\n", i+1)
			} else {
				summary.WriteString("No new check will be assigned by this report. If a board is waiting for reconciliation, name that next step.\n")
			}
		}
		if proof := s.projectCitation(review); proof != "" {
			fmt.Fprintf(&summary, "Independent observation to cite verbatim in report evidence: %q\n", proof)
		}
		if proof := s.projectIntegrationCitation(review); proof != "" {
			fmt.Fprintf(&summary, "Combined scenario observation to cite verbatim in report evidence too: %q\n", proof)
		}
		summary.WriteString(s.projectDigest(review))
	case projectRecheck:
		group := p.group(s.Items[s.assignmentRoot(i)].ID)
		g := p.Groups[group]
		if g.Recheck > 0 {
			source := p.Groups[g.Recheck-1]
			fmt.Fprintf(&summary, "Recheck for %v against implementation group %d board=%s previous proof=%s.\n", g.Numbers, g.Recheck, frameToken(source.Board), frameToken(source.VerifiedBy))
		} else {
			fmt.Fprintf(&summary, "Integrated version changed after observation %s. Verify %v against the current tree. Do not repeat the implementation.\n", frameToken(g.Reverify), g.Numbers)
		}
		if flow, dev := s.development(); dev {
			fmt.Fprintf(&summary, "Delegate one independent check to role %s.\n", frameToken(flow.verify))
		} else {
			summary.WriteString("Delegate one independent check to a read-only role.\n")
		}
		summary.WriteString(p.groupGoal(group + 1))
	case projectDelivery:
		root := s.Items[s.assignmentRoot(i)]
		group := p.group(root.ID)
		g := p.Groups[group]
		if len(g.Unavailable) > 0 {
			fmt.Fprintf(&summary, "Unavailable role holders on this board: %q. Preserve the plan, inspect existing work and use only the assigned role.\n", g.Unavailable)
		}
		if len(g.Previous) > 0 {
			fmt.Fprintf(&summary, "Previous boards=%v. Inspect their outcomes and the current artifact before acting. Reuse valid results. Never repeat an unconfirmed external action.\n", g.Previous)
		}
		fmt.Fprintf(&summary, "Delivery group %d. Every original request needs independent verification: %v.\n%s", group+1, g.Numbers, p.groupGoal(group+1))
		for i, part := range s.Items {
			if part.WaitReason == WaitProjectPaths && s.Items[s.assignmentRoot(i)].ID == root.ID {
				summary.WriteString("\nAnother local Work holds overlapping paths. Keep unrelated tasks moving. For a needed result, use work_read project_path_peers with the waiting task's item_id and send one message_work request with this itemId to a returned address. That task can wait up to 30 minutes for the handoff. The accepted plan still defines the paths and checks.")
				break
			}
		}
		for i, part := range s.Items {
			if part.WaitReason == WaitProjectExchange && s.Items[s.assignmentRoot(i)].ID == root.ID {
				fmt.Fprintf(&summary, "\nTask %s waits for the requested exchange. On a confirmed result, use retask if its goal changes or accept_exchange_result if its goal stands. A refusal or expiry permits ordinary isolated work when paths are free.", frameToken(part.ID))
				break
			}
		}
		if _, dev := s.development(); !dev {
			summary.WriteString("\nDelegate the work to available roles. The last part must be a separate independent check after all implementation siblings. It submits verified evidence for every number. If unavailable, report blocked.")
		}
		if p.Boxes {
			if _, dev := s.development(); dev {
				summary.WriteString("\nThe computer records only the accepted plan's paths in an isolated Work copy at successful hand-in. List exact new files in the plan. No manual Git commit, push or edits outside the plan. Acceptance checks the integrated Work copy.")
			} else {
				summary.WriteString("\nCustom isolated board. Post implementation roles then a distinct independent verification role following every implementation in one delegation. Use only a permitted commit tool in the assigned copy. Missing tool is a blocker.")
			}
		}
	case projectAdvisor:
		summary.WriteString("Independent project intake analysis. Read only. Find evidence, overlapping requirements, conflicts, dependencies and suitable checks. Return findings to the organizer. Never change files or publish.")
	}
	c.section("Project phase "+phase, []string{summary.String()}, 12<<10)
	return phase
}

// relatedGroups presents lexical candidates, not decisions. Similarity alone
// cannot discard a condition, treat a later request as done, or infer authority.
func (s State) relatedGroups(page ProjectPage) string {
	p := s.Project
	if len(p.Groups) == 0 {
		return ""
	}
	type candidate struct{ number, score int }
	var candidates []candidate
	words := make(map[string]bool)
	for _, n := range page.Numbers {
		for word := range strings.FieldsSeq(strings.ToLower(p.Needs[n-1].Text)) {
			words[strings.Trim(word, ".,:!?()")] = true
		}
	}
	for i, g := range p.Groups {
		score := 0
		for _, n := range g.Numbers {
			for w := range strings.FieldsSeq(strings.ToLower(p.Needs[n-1].Text)) {
				if len(w) > 3 && words[strings.Trim(w, ".,:!?()")] {
					score++
				}
			}
		}
		if score > 0 {
			candidates = append(candidates, candidate{i + 1, score})
		}
	}
	slices.SortStableFunc(candidates, func(a, b candidate) int { return b.score - a.score })
	var b strings.Builder
	for _, c := range candidates[:min(8, len(candidates))] {
		g := p.Groups[c.number-1]
		fmt.Fprintf(&b, "Possible overlap G%d %q needs=%v accepted=%t dispatched=%t sample=%q\n", c.number, oneLine(g.Title, 160), g.Numbers, g.VerifiedBy != "", g.Board != "", oneLine(p.Needs[g.Numbers[0]-1].Text, 200))
	}
	return b.String()
}

// A final report cites one real observation. A request by number cites that
// exact condition. Neither a fresh model assertion nor a different check
// establishes that the independent acceptance happened.
func (s State) projectCitation(r ProjectReview) string {
	p := s.Project
	if r.StatusChanged || r.Version != p.Version || r.Cause != "final" && r.Cause != "remainder" && r.Number == 0 {
		return ""
	}
	for _, g := range slices.Backward(p.Groups) {
		if !p.proofCurrent(g) || r.Number != 0 && !slices.Contains(g.Numbers, r.Number) {
			continue
		}
		ai := s.attemptIndexByID(g.VerifiedBy)
		if ai < 0 || s.Attempts[ai].Result == nil {
			continue
		}
		number := r.Number
		if number == 0 {
			number = g.Numbers[0]
		}
		prefix := "#" + strconv.Itoa(number) + " "
		for _, v := range s.Attempts[ai].Result.Evidence {
			if strings.HasPrefix(v, prefix) {
				return v
			}
		}
	}
	return ""
}

// Count attempts in this project's assignment trees. Historical attempts
// still cost work after a replan. Unrelated Work turns and observations do not.
func (s State) projectTreeMembers() map[string]bool {
	members := make(map[string]bool, len(s.Items))
	var roots []string
	for _, page := range s.Project.Pages {
		roots = append(roots, page.Root, page.Organizer)
		roots = append(roots, page.Previous...)
	}
	for _, group := range s.Project.Groups {
		roots = append(roots, group.Board)
		roots = append(roots, group.Previous...)
	}
	for _, review := range s.Project.Reviews {
		roots = append(roots, review.ItemID)
	}
	children := make(map[string][]string)
	for _, it := range s.Items {
		parent := it.ParentID
		if parent == "" {
			parent = it.ReviewOf
		}
		if parent != "" && it.Kind != ItemKindObservation {
			children[parent] = append(children[parent], it.ID)
		}
	}
	for len(roots) != 0 {
		id := roots[0]
		roots = roots[1:]
		if id == "" || members[id] {
			continue
		}
		members[id] = true
		roots = append(roots, children[id]...)
	}
	return members
}

func (s State) projectDigest(r ProjectReview) string {
	p := s.Project
	var out strings.Builder
	var tokens, unknown, attempts int64
	members := s.projectTreeMembers()
	for _, a := range s.Attempts {
		if !members[a.ItemID] || a.ParticipantID == AmbientID {
			continue
		}
		attempts++
		if a.OutputTokens == 0 {
			unknown++
		}
		tokens += a.OutputTokens
	}
	verified, unplanned, blocked, previous := 0, 0, 0, 0
	for _, g := range p.Groups {
		if p.proofCurrent(g) {
			verified += len(g.Numbers)
		} else if g.VerifiedBy != "" {
			previous += len(g.Numbers)
		}
		if g.Blocker != "" {
			blocked += len(g.Numbers)
		}
	}
	for i, page := range p.Pages {
		if !page.Planned {
			unplanned += len(page.Numbers)
		}
		if page.Blocker != "" {
			fmt.Fprintf(&out, "Page %d %v blocked %q\n", i+1, page.Numbers, oneLine(page.Blocker, 160))
		}
	}
	fmt.Fprintf(&out, "Original conditions=%d verified=%d blocked in groups=%d not planned=%d. Project attempts=%d reported output tokens=%d attempts without measurement=%d. Last confirmed change ms=%d.\n", len(p.Needs), verified, blocked, unplanned, attempts, tokens, unknown, p.LastChangeMs)
	if previous > 0 {
		if p.deliveryFailed() {
			fmt.Fprintf(&out, "Historical checks only=%d. The pinned monitor recorded a delivery failure. These conditions have no current acceptance.\n", previous)
		} else {
			fmt.Fprintf(&out, "Historical checks only=%d. Their integrated version may have changed. These conditions still require verification.\n", previous)
		}
	}
	for _, h := range p.ProviderHolds {
		if h.ParticipantID != AmbientID && h.UntilMs > r.OpenedMs {
			fmt.Fprintf(&out, "Provider limit for participant %s until ms=%d. Other participants may continue. Reconcile any unknown effect first.\n", frameToken(h.ParticipantID), h.UntilMs)
		}
	}
	for _, d := range p.Directions[max(0, len(p.Directions)-3):] {
		fmt.Fprintf(&out, "Direction %d by %s %q because %q\n", d.Seq, frameToken(d.Author), oneLine(d.Goal, 240), oneLine(d.Reason, 240))
	}
	if r.OpenedMs > 0 && p.LastChangeMs > 0 && r.OpenedMs >= p.LastChangeMs {
		fmt.Fprintf(&out, "Elapsed since confirmed progress: %d minutes.\n", (r.OpenedMs-p.LastChangeMs)/60_000)
	}
	for i, it := range s.Items {
		if it.State != ItemWaiting || it.WaitReason == WaitDependency {
			continue
		}
		root := s.Items[s.assignmentRoot(i)].ID
		if p.group(root) < 0 && p.page(root) < 0 {
			continue
		}
		fmt.Fprintf(&out, "Pending %s participant=%s reason=%s detail=%q last issue=%q\n", frameToken(it.ID), frameToken(it.AssigneeID), it.WaitReason, oneLine(it.WaitDetail, 100), oneLine(it.FailureReason, 140))
		if out.Len() > 4500 {
			out.WriteString("More pending tasks available via list_tasks.\n")
			break
		}
	}
	if r.Number > 0 {
		if r.Number > len(p.Needs) {
			out.WriteString("No request with this number.\n")
			return out.String()
		}
		need := p.Needs[r.Number-1]
		fmt.Fprintf(&out, "Requested #%d by %s source %s: %q\n", r.Number, frameToken(need.Origin), frameToken(need.Source), need.Text)
	}
	// Critical problems precede the most recent deliveries. Detail is bounded,
	// and a request for a specific number always gets that record first.
	count := 0
	for _, urgent := range []bool{true, false} {
		for i, g := range slices.Backward(p.Groups) {
			if (g.Blocker != "") != urgent || r.Number != 0 && !slices.Contains(g.Numbers, r.Number) {
				continue
			}
			if count == 16 {
				out.WriteString("Partial detail. Ask for a request number or use list_tasks.\n")
				return out.String()
			}
			count++
			fmt.Fprintf(&out, "G%d %q %v priority=%d after=%v board=%s blocker=%q proof=%s priorBoards=%d", i+1, oneLine(g.Title, 128), g.Numbers, g.Priority, g.After, frameToken(g.Board), oneLine(g.Blocker, 160), frameToken(g.VerifiedBy), len(g.Previous))
			if j := s.itemIndex(g.Board); j >= 0 {
				fmt.Fprintf(&out, " state=%s", s.Items[j].State)
			}
			if g.VerifiedBy != "" && !p.proofCurrent(g) {
				fmt.Fprintf(&out, " previous version only=%q", oneLine(g.CheckedRevision, 96))
			} else if j := s.attemptIndexByID(g.VerifiedBy); g.VerifiedBy != "" && j >= 0 && s.Attempts[j].Result != nil && len(s.Attempts[j].Result.Evidence) > 1 {
				if receipt := s.Attempts[j].Result.Delivery.Description(); receipt != "" {
					fmt.Fprintf(&out, " %s", receipt)
				}
				for _, v := range s.Attempts[j].Result.Evidence[1:] {
					if r.Number == 0 || strings.HasPrefix(v, "#"+strconv.Itoa(r.Number)+" ") {
						fmt.Fprintf(&out, " %q", oneLine(v, 220))
					}
				}
			}
			out.WriteByte('\n')
		}
	}
	return out.String()
}
