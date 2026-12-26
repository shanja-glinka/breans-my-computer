package work

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// The sections of the data layer that let a participant judge what it accepts and what it organizes (IMPL-067 B1): the
// parts waiting for the acceptance of the participant, with their canonical acceptance packets, and the picture of the
// work the cooperator is shown. accept_part takes a part only when the data layers the participant was shown hold the
// whole current packet for the part (AcceptPart, CodeResultNotShown).
const (
	// contextAcceptResultCap bounds one page of the canonical acceptance packet, its label included. It is three times
	// the cap of a result elsewhere.
	contextAcceptResultCap = 3 * contextResultCap
	// contextAcceptCap bounds the section of the parts waiting for acceptance: one packet page at its cap fits it with the
	// lines that introduce it, and smaller parts after it.
	contextAcceptCap = contextAcceptResultCap + 8<<10
	// contextPictureCap bounds the picture of the work and contextPictureLine one line of it.
	contextPictureCap  = 8 << 10
	contextPictureLine = 2 * contextAssignLine
	contextPictureGoal = 120
)

// Titles of the sections of acceptance and of the picture of the work.
const (
	titleAccept  = "Parts waiting for your acceptance (accept_part is refused until you were shown every page of the current packet)"
	titlePicture = "Picture of the work (roles, who is busy, the roots of the work, human-root tasks including children, reviews and fixes, and items below yours)"
)

// CodeResultNotShown is the code of ErrInvalidTransition for an accept_part whose part has a result that the data layers
// shown to the participant did not hold whole: the layer of the attempt that accepts and the layers of its earlier turns
// that it answered (IMPL-067 B1). A result longer than its cap is shown one part per turn, so the acceptance waits until
// every part was shown; the participant reads the next part after a continue.
const CodeResultNotShown = "result_not_shown"

// awaitingAcceptance returns the positions of the internal parts the participant may accept now, in the order of the work:
// it is their author, they are submitted, their review does not stand in the way, and their result is not its own (K124).
// They are the parts SignalPartSubmitted tells it about.
func (s State) awaitingAcceptance(self string) []int {
	var out []int
	for i := range s.Items {
		if s.partAwaitsAcceptance(i, self) {
			out = append(out, i)
		}
	}
	return out
}

// partAwaitsAcceptance checks the specific part without looking up other pending acceptances.
func (s State) partAwaitsAcceptance(ii int, actor string) bool {
	it := s.Items[ii]
	if !it.internalPart() || it.State != ItemSubmitted || it.AuthorID != actor || !s.reviewClear(ii) {
		return false
	}
	r := s.standingResult(ii)
	return r != nil && r.SubmittedBy != actor
}

// acceptResult returns the canonical acceptance packet of the part at position ii. Its stable source identity names the
// item and standing result/review versions, while its digest changes with every source value. Rendering and the guard use
// this same entry, so a changed packet cannot inherit coverage from pages of an earlier version.
func (s State) acceptResult(ii int) longEntry {
	entry, _ := s.acceptancePacket(ii)
	return entry
}

// acceptancePacket returns the canonical acceptance packet and its exact source version. It is the one producer used by
// both the normal context and read_result_packet, so the full primary data and its page boundaries cannot drift apart.
func (s State) acceptancePacket(ii int) (packet longEntry, sourceVersion string) {
	it := s.Items[ii]
	result := s.standingResult(ii)
	standingAttempt := s.standingAttempt(ii)
	stale := standingAttempt >= 0 && s.Attempts[standingAttempt].StaleConditions
	reviewRole := s.reviewBy(it.Role)
	reviewIndex := s.latestReview(ii)
	var reviewItem *Item
	var reviewResult *Result
	if reviewIndex >= 0 {
		reviewItem = &s.Items[reviewIndex]
		reviewResult = s.lastResult(reviewItem.ID)
	}
	changes := s.conditionsSinceJudgment(ii, standingAttempt, reviewItem)

	fields := []string{
		"acceptance-packet-v1", "item-id", it.ID, "item-revision", strconv.FormatInt(it.Revision, 10),
		"item-role", it.Role, "goal", it.Goal,
		"result-present", strconv.FormatBool(result != nil),
	}
	var delivery string
	if result != nil {
		fields = append(fields, "result-attempt", result.AttemptID, "result-submitter", result.SubmittedBy, "result-text", result.Text,
			"result-evidence-count", strconv.Itoa(len(result.Evidence)))
		for _, evidence := range result.Evidence {
			fields = append(fields, "result-evidence", evidence)
		}
		if delivery = result.Delivery.Description(); delivery != "" {
			fields = append(fields, "project-delivery", delivery, "delivery-check", result.Delivery.ToolDigest, "delivery-receipt", result.Delivery.ReceiptDigest)
		}
	}
	manifest := s.batchManifest(it.ID)
	if manifest != "" {
		fields = append(fields, "batch-checks", manifest)
	}
	fields = append(fields, "stale-conditions", strconv.FormatBool(stale), "review-role", reviewRole,
		"review-present", strconv.FormatBool(reviewItem != nil))
	if reviewItem != nil {
		fields = append(fields, "review-item", reviewItem.ID, "review-revision", strconv.FormatInt(reviewItem.Revision, 10),
			"reviewer", reviewItem.AssigneeID, "review-goal", reviewItem.Goal,
			"review-result-present", strconv.FormatBool(reviewResult != nil))
		if reviewResult != nil {
			fields = append(fields, "review-result-attempt", reviewResult.AttemptID, "review-result-submitter", reviewResult.SubmittedBy,
				"review-result-text", reviewResult.Text, "review-evidence-count", strconv.Itoa(len(reviewResult.Evidence)))
			for _, evidence := range reviewResult.Evidence {
				fields = append(fields, "review-evidence", evidence)
			}
		}
	}
	if changes != "" {
		fields = append(fields, "conditions-after-judgment", changes)
	}
	version := acceptancePacketVersion(fields)
	what := fmt.Sprintf("acceptance packet for part [%s] version %s", frameToken(it.ID), version)
	var body strings.Builder
	fmt.Fprintf(&body, "Acceptance packet version: %s\nPart: [%s]\nRole: %s\nGoal:\n%s\n",
		version, frameToken(it.ID), frameToken(it.Role), it.Goal)
	if delivery != "" {
		body.WriteString(delivery + "\n")
	}
	if result == nil {
		body.WriteString("Result source: none\nResult:\n\nEvidence (0): none\n")
	} else {
		fmt.Fprintf(&body, "Result source: attempt [%s] by %s\nResult:\n%s\nEvidence (%d):\n",
			frameToken(result.AttemptID), frameToken(result.SubmittedBy), result.Text, len(result.Evidence))
		if len(result.Evidence) == 0 {
			body.WriteString("none\n")
		}
		for i, evidence := range result.Evidence {
			fmt.Fprintf(&body, "Evidence %d:\n%s\n", i+1, evidence)
		}
	}
	switch {
	case reviewRole == "":
		body.WriteString("Review: this role has no reviewer.\n")
	case reviewItem == nil:
		fmt.Fprintf(&body, "Review: role %s has no completed review.\n", frameToken(reviewRole))
	default:
		fmt.Fprintf(&body, "Review source: item [%s], role %s, reviewer %s\nReview grounds (full review goal):\n%s\n",
			frameToken(reviewItem.ID), frameToken(reviewRole), frameToken(reviewItem.AssigneeID), reviewItem.Goal)
		if reviewResult == nil {
			body.WriteString("Review outcome: no result.\n")
		} else {
			fmt.Fprintf(&body, "Review outcome source: attempt [%s] by %s\nReview outcome and grounds:\n%s\nReview evidence (%d):\n",
				frameToken(reviewResult.AttemptID), frameToken(reviewResult.SubmittedBy), reviewResult.Text, len(reviewResult.Evidence))
			if len(reviewResult.Evidence) == 0 {
				body.WriteString("none\n")
			}
			for i, evidence := range reviewResult.Evidence {
				fmt.Fprintf(&body, "Review evidence %d:\n%s\n", i+1, evidence)
			}
		}
	}
	if manifest != "" {
		body.WriteString(manifest + "\n")
	}
	switch {
	case changes != "":
		body.WriteString("Conditions: stale_conditions. The last judgment did not cover the following conditions. Check what changed before accepting. A previous check alone cannot establish the new outcome.\n")
		body.WriteString(changes)
	case stale:
		body.WriteString("Conditions: stale_conditions; this result was made without a newer standing condition of its root.\n")
	default:
		body.WriteString("Conditions: the result was made with the standing conditions of its root.\n")
	}
	return longEntry{what: what, text: body.String()}, version
}

// conditionsSinceJudgment closes the gap between a submission (or its approval)
// and acceptance. A later owner correction changes just the affected root's
// packet, even when the accepting turn already read every page of the old one.
func (s State) conditionsSinceJudgment(ii, standing int, review *Item) string {
	if standing < 0 || len(s.Conditions) == 0 {
		return ""
	}
	judge := s.Attempts[standing]
	if review != nil && review.ReviewOf == judge.ItemID {
		if ai := s.resultAttempt(review.ID); ai > standing {
			judge = s.Attempts[ai]
		}
	}
	root := s.Items[s.assignmentRoot(ii)].ID
	var changes strings.Builder
	for _, c := range s.Conditions {
		if c.RootItemID != root || c.Seq <= judge.Snapshot.ConditionsUpTo || c.ExecutionRequestID != "" && c.ExecutionRequestID == judge.ExecutionRequestID {
			continue
		}
		changes.WriteString(s.conditionEntry(c))
	}
	return changes.String()
}

// acceptancePacketVersion hashes length-delimited source fields so different field boundaries always produce different
// packet identities, even when source text itself contains newlines or packet labels.
func acceptancePacketVersion(fields []string) string {
	h := sha256.New()
	for _, field := range fields {
		_, _ = fmt.Fprintf(h, "%d:", len(field))
		_, _ = h.Write([]byte(field))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// seenLayers returns the data layers of the turns of the participant that it answered, newest first: the turns that were
// provided (submitted, suspended or continued) and the turns whose answer the work refused (ReasonInvalidActionOutput),
// since the model read their layer as well. A turn that failed otherwise may never have reached the model.
func (s State) seenLayers(participantID string) []string {
	var out []string
	for _, a := range slices.Backward(s.Attempts) {
		if a.ParticipantID != participantID {
			continue
		}
		switch {
		case a.Outcome == OutcomeSubmitted, a.Outcome == OutcomeSuspended, a.Outcome == OutcomeContinued:
		case a.Outcome == OutcomeFailed && a.FailureReason == ReasonInvalidActionOutput:
		default:
			continue
		}
		out = append(out, a.Snapshot.Context)
	}
	return out
}

// shownIn reports whether any of the layers holds text whole.
func shownIn(layers []string, text string) bool {
	return slices.ContainsFunc(layers, func(layer string) bool { return shownWhole(layer, text) })
}

// unseenParts returns the parts of the entry, from one, that none of the layers holds whole as a section of entryCap
// writes them, and how many parts the entry has: one for an entry within the cap.
func unseenParts(layers []string, e longEntry, entryCap int) (missing []int, n int) {
	pages := entryPages(e, entryCap)
	for k, page := range pages {
		if !shownIn(layers, page) {
			missing = append(missing, k+1)
		}
	}
	return missing, len(pages)
}

// entryPages returns exactly the whole entry or the individually labeled pages a section renders for it.
func entryPages(e longEntry, entryCap int) []string {
	if len(e.text) <= entryCap {
		return []string{e.text}
	}
	what := e.partName()
	parts := splitParts(e.text, entryCap-contextPartLabel-len(what))
	pages := make([]string, len(parts))
	for k := range parts {
		pages[k] = partText(what, parts, k)
	}
	return pages
}

// hasNewAcceptancePage reports whether attempt contains a canonical page of a currently pending packet that no earlier
// completed snapshot of this participant contained whole. A page counts only once for its exact packet version.
func (s State) hasNewAcceptancePage(prev State, attempt Attempt, coverage AcceptancePageCoverage) bool {
	switch attempt.Outcome {
	case OutcomeSubmitted, OutcomeSuspended, OutcomeContinued:
	default:
		return false
	}
	participant := attempt.ParticipantID
	coverage = acceptanceCoverageForParticipant(coverage, participant)
	for _, ii := range s.awaitingAcceptance(participant) {
		entry, version := s.acceptancePacket(ii)
		for pageIndex, page := range entryPages(entry, contextAcceptResultCap) {
			ref := AcceptancePageRef{ItemID: s.Items[ii].ID, PacketVersion: version, PageNumber: pageIndex + 1}
			seenText := false
			for _, earlier := range prev.Attempts {
				if earlier.ParticipantID != participant {
					continue
				}
				switch earlier.Outcome {
				case OutcomeSubmitted, OutcomeSuspended, OutcomeContinued:
				default:
					continue
				}
				if shownWhole(earlier.Snapshot.Context, page) {
					seenText = true
					break
				}
			}
			if seenText || acceptancePageCovered(coverage.Prior, ref) {
				continue
			}
			if acceptancePageCovered(coverage.Current, ref) || shownWhole(attempt.Snapshot.Context, page) {
				return true
			}
		}
	}
	return false
}

// refuseUnseenResult refuses the acceptance of the part at position ii from the attempt at position ai when the layers the
// participant of the attempt was shown do not hold the whole current acceptance packet (CodeResultNotShown).
func (s State) refuseUnseenResult(ii, ai int, coverage AcceptancePageCoverage) error {
	att := s.Attempts[ai]
	coverage = acceptanceCoverageForParticipant(coverage, att.ParticipantID)
	layers := append([]string{att.Snapshot.Context}, s.seenLayers(att.ParticipantID)...)
	entry, version := s.acceptancePacket(ii)
	pages := entryPages(entry, contextAcceptResultCap)
	var missing []int
	for pageIndex, page := range pages {
		ref := AcceptancePageRef{ItemID: s.Items[ii].ID, PacketVersion: version, PageNumber: pageIndex + 1}
		if shownIn(layers, page) || acceptancePageCovered(coverage.Current, ref) || acceptancePageCovered(coverage.Prior, ref) {
			continue
		}
		missing = append(missing, pageIndex+1)
	}
	n := len(pages)
	if len(missing) == 0 {
		return nil
	}
	id := s.Items[ii].ID
	if n == 1 {
		return coded(ErrInvalidTransition, CodeResultNotShown,
			"the acceptance packet for part %q was not shown to you whole; it stands under %q in your next turn, read it there before you accept the part", id, titleAccept)
	}
	shown := make([]string, len(missing))
	for i, k := range missing {
		shown[i] = strconv.Itoa(k)
	}
	return coded(ErrInvalidTransition, CodeResultNotShown,
		"the acceptance packet for part %q has %d pages and pages %s were not shown to you yet; take continue to read the next page, then accept the part", id, n, strings.Join(shown, ", "))
}

func acceptancePageCovered(pages []AcceptancePageRef, want AcceptancePageRef) bool {
	return slices.Contains(pages, want)
}

func acceptanceCoverageForParticipant(coverage AcceptancePageCoverage, participantID string) AcceptancePageCoverage {
	if coverage.ParticipantID != participantID {
		return AcceptancePageCoverage{}
	}
	return coverage
}

// forPart selects the tree attached to this part, including a failed or missing check.
func (coverage AcceptancePageCoverage) forPart(itemID string) AcceptancePageCoverage {
	if coverage.Trees != nil {
		tree := coverage.Trees[itemID]
		coverage.TreeFixed, coverage.TreeDigest = tree.Fixed, tree.Digest
	}
	return coverage
}

// acceptBlock is one part of the section of acceptance: the lines that introduce the packet and the text of the whole
// packet, or the page of that text this turn shows, each written as the section writes an entry.
type acceptBlock struct {
	head string
	body string
	seen bool // the participant was shown the whole packet before this turn
}

// acceptSection writes the canonical packet for each part the participant may accept (IMPL-067 B1): the full goal,
// result and evidence, the full relevant review grounds, source identities, and the condition marker. A packet over
// contextAcceptResultCap is shown one page per turn; the position follows the turns of the participant, not of one item,
// because the coordination and inbox items that take the notice change from turn to turn. Settle raises the notice again
// after a turn that read only some pages (readingParts), so the next page has a turn. The packets the participant was not
// shown whole come first;
// a part that does not fit is counted in a mark and comes in a next turn. Nothing is written when no part waits.
func (c *contextBuilder) acceptSection(s State, it Item) {
	self := it.AssigneeID
	pending := s.awaitingAcceptance(self)
	if s.Project != nil && !it.serving() {
		pending = slices.DeleteFunc(pending, func(i int) bool {
			return s.Items[i].ParentID != it.ID
		})
	}
	if len(pending) == 0 {
		return
	}
	header := "## " + titleAccept + "\n"
	if c.room() < len(header)+64 {
		c.omitted = append(c.omitted, fmt.Sprintf("Parts waiting for your acceptance (%d, shown in the next turn)", len(pending)))
		return
	}
	seen := s.seenLayers(self)
	prev := ""
	if len(seen) > 0 {
		prev = seen[0]
	}
	var fresh, known []acceptBlock
	for _, ii := range pending {
		b := s.acceptBlock(ii, seen, prev)
		if b.seen {
			known = append(known, b)
		} else {
			fresh = append(fresh, b)
		}
	}
	blocks := slices.Concat(fresh, known)
	c.out.WriteString(header)
	budget := min(contextAcceptCap, c.room()-len(header))
	used := 0
	for i, b := range blocks {
		size := len(b.head) + len(b.body) + 2
		if used+size > budget {
			fmt.Fprintf(&c.out, "[not shown: %d more parts waiting for your acceptance, they will be shown in the next turns]\n", len(blocks)-i)
			break
		}
		c.out.WriteString(b.head)
		c.out.WriteString("\n")
		c.out.WriteString(b.body)
		c.out.WriteString("\n")
		used += size
	}
	c.out.WriteString("\n")
}

// acceptBlock renders the part at position ii for its author: seen are the layers of its earlier turns, newest first,
// and prev the newest of them, which selects the part of a long result this turn shows.
func (s State) acceptBlock(ii int, seen []string, prev string) acceptBlock {
	it := s.Items[ii]
	entry := s.acceptResult(ii)
	body, k, parts := entry.shownPart(contextAcceptResultCap, prev)
	missing, n := unseenParts(seen, entry, contextAcceptResultCap)
	var b strings.Builder
	fmt.Fprintf(&b, "Part [%s] for you to accept; %s", frameToken(it.ID), entry.what)
	if r := s.standingResult(ii); r != nil {
		b.WriteString(", result by " + frameToken(r.SubmittedBy))
	}
	if it.Role != "" {
		b.WriteString(", role " + frameToken(it.Role))
	}
	b.WriteString(".\n")
	if parts == nil {
		b.WriteString("Packet: whole, below.")
	} else {
		read := n - len(missing)
		if slices.Contains(missing, k+1) {
			read++
		}
		fmt.Fprintf(&b, "Packet: in %d pages, one per turn; this turn shows page %d, you will have read %d of %d. Take continue to read the next page; accept_part is refused until you have read every page.",
			len(parts), k+1, read, len(parts))
	}
	return acceptBlock{head: neutralize(b.String()), body: neutralize(body), seen: len(missing) == 0}
}

// latestReview returns the position of the latest done review of the chain of the item at position ii (the item and its
// fixes), or -1.
func (s State) latestReview(ii int) int {
	chain := map[string]bool{s.Items[ii].ID: true}
	for _, f := range s.Items {
		if f.FixOf != "" && f.ParentID == s.Items[ii].ID {
			chain[f.ID] = true
		}
	}
	latest := -1
	for i, r := range s.Items {
		if r.ReviewOf == "" || !chain[r.ReviewOf] || r.State != ItemDone {
			continue
		}
		if latest < 0 || r.AcceptedSeq > s.Items[latest].AcceptedSeq {
			latest = i
		}
	}
	return latest
}

// pictureSection writes the picture of the work for the cooperator (IMPL-067 B1): the roles with their holders and
// reviewers, how busy every participant that runs items is, and the tasks of the work it organizes, the roots of the work
// whoever runs them and every item below an item of the cooperator, open ones first, with their state, executor, parent
// and dependencies. Each entry is one line and the values of the store go through frameToken; what does not fit is
// counted in a mark.
func (c *contextBuilder) pictureSection(s State) {
	lines := s.pictureLines()
	if len(lines) == 0 {
		return
	}
	header := "## " + titlePicture + "\n"
	if c.room() < len(header)+64 {
		c.omitted = append(c.omitted, "Picture of the work")
		return
	}
	c.out.WriteString(header)
	budget := min(contextPictureCap, c.room()-len(header))
	used := 0
	for i, line := range lines {
		if used+len(line)+1 > budget {
			fmt.Fprintf(&c.out, "[not shown: %d more lines]\n", len(lines)-i)
			break
		}
		c.out.WriteString(line)
		c.out.WriteString("\n")
		used += len(line) + 1
	}
	c.out.WriteString("\n")
}

// pictureLines returns the lines of the picture of the work.
func (s State) pictureLines() []string {
	lines := []string{"Roles and their holders:"}
	for _, key := range s.roleKeys() {
		var holders []string
		for _, p := range s.Work.Participants {
			if p.kind() != ParticipantAmbient && slices.Contains(p.Roles, key) {
				holders = append(holders, frameToken(p.ID))
			}
		}
		line := "- role " + frameToken(key) + ": "
		if len(holders) == 0 {
			line += "nobody holds it"
		} else {
			line += strings.Join(holders, ", ")
		}
		if by := s.reviewBy(key); by != "" {
			line += " (reviewed by role " + frameToken(by) + ")"
		}
		lines = append(lines, oneLine(line, contextPictureLine))
	}
	lines = append(lines, "Who is busy (open tasks, running now):")
	for _, p := range s.Work.Participants {
		if p.kind() == ParticipantAmbient {
			continue
		}
		open, running := 0, 0
		for _, it := range s.Items {
			if it.AssigneeID != p.ID || it.kind() != ItemKindTask || !openItem(it) {
				continue
			}
			open++
			if it.State == ItemRunning {
				running++
			}
		}
		line := "- " + frameToken(p.ID) + ": idle"
		if open > 0 {
			line = fmt.Sprintf("- %s: %d open, %d running", frameToken(p.ID), open, running)
		}
		lines = append(lines, oneLine(line, contextPictureLine))
	}
	lines = append(lines, s.queueLines()...)
	shown := s.pictureItems()
	if len(shown) == 0 {
		return lines
	}
	lines = append(lines, "Items (open first):")
	var closed []string
	for _, ii := range shown {
		line := s.pictureItem(ii)
		if openItem(s.Items[ii]) {
			lines = append(lines, line)
		} else {
			closed = append(closed, line)
		}
	}
	return append(lines, closed...)
}

// roleKeys returns the roles of the work in the order of its configuration, then the roles participants hold that it
// does not name.
func (s State) roleKeys() []string {
	var keys []string
	for _, spec := range s.Work.Roles {
		if !slices.Contains(keys, spec.Key) {
			keys = append(keys, spec.Key)
		}
	}
	for _, p := range s.Work.Participants {
		for _, r := range p.Roles {
			if !slices.Contains(keys, r) {
				keys = append(keys, r)
			}
		}
	}
	return keys
}

// pictureItems returns the positions of the tasks the picture lists, in the order of the work: its roots, every task in an
// accepted human-root subtree, the cooperator's tasks and their descendants, and the fixes and reviews of those tasks.
func (s State) pictureItems() []int {
	coop := s.cooperator()
	in := make([]bool, len(s.Items))
	for i, it := range s.Items {
		if it.kind() != ItemKindTask {
			continue
		}
		root := s.Items[s.assignmentRoot(i)]
		in[i] = it.ParentID == "" || it.AssigneeID == coop || s.inCooperatorSubtree(i) || isAnswerRoot(root)
	}
	var out []int
	for i, it := range s.Items {
		if it.kind() != ItemKindTask {
			continue
		}
		for _, target := range []string{it.ReviewOf, it.FixOf} {
			if ti := s.itemIndex(target); target != "" && ti >= 0 && in[ti] {
				in[i] = true
			}
		}
		if in[i] {
			out = append(out, i)
		}
	}
	return out
}

// pictureItem renders one task of the picture on one line.
func (s State) pictureItem(ii int) string {
	it := s.Items[ii]
	line := fmt.Sprintf("- [%s] %s", frameToken(it.ID), frameToken(string(it.State)))
	if it.State == ItemWaiting && it.WaitReason != "" {
		line += ": " + frameToken(string(it.WaitReason))
	}
	switch {
	case it.AssigneeID != "":
		line += " | executor " + frameToken(it.AssigneeID)
	case it.queued():
		line += " | queued for role " + frameToken(it.QueueRole)
	default:
		line += " | no executor"
	}
	if it.Role != "" && !it.queued() {
		line += " (role " + frameToken(it.Role) + ")"
	}
	switch {
	case it.ReviewOf != "":
		line += " | reviews [" + frameToken(it.ReviewOf) + "]"
	case it.FixOf != "":
		line += " | fixes [" + frameToken(it.FixOf) + "]"
	case it.ParentID == "":
		line += " | root"
	default:
		line += " | parent [" + frameToken(it.ParentID) + "]"
	}
	if len(it.DependsOn) > 0 {
		deps := make([]string, 0, len(it.DependsOn))
		for _, id := range it.DependsOn {
			state := "unknown"
			if di := s.itemIndex(id); di >= 0 {
				state = string(s.Items[di].State)
			}
			deps = append(deps, "["+frameToken(id)+"] "+frameToken(state))
		}
		line += " | depends on " + strings.Join(deps, ", ")
	}
	return oneLine(line+" | goal: "+oneLine(it.Goal, contextPictureGoal), contextPictureLine)
}
