package work

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// The page bounds a single planning turn, never the number of requests in a
// project. The split also leaves room for the previous decisions and peers.
const (
	projectPageSize  = 24
	projectPageBytes = 6 << 10
	projectMaxGroup  = 12
)

func (p *Project) validNumbers(numbers []int, limit int) bool {
	if len(numbers) == 0 || len(numbers) > limit {
		return false
	}
	for i, n := range numbers {
		if n < 1 || n > len(p.Needs) || slices.Contains(numbers[:i], n) {
			return false
		}
	}
	return true
}

// Validate checks ledger references before a stored project can be resumed.
func (p Project) Validate() error {
	if p.NoticeRetryMs < 0 || p.NoticeVersion > p.Version || p.NoticeFailures < 0 || p.NoticeFailures > projectNoticeLimit ||
		(p.NoticeFailures > 0) != (p.NoticeFailure != "") || (p.NoticeFailures > 0) != (p.NoticeVersion > 0) ||
		(p.NoticeRetryMs != 0) != (p.NoticeFailures > 0 && !p.noticeHeld()) {
		return fmt.Errorf("%w: inconsistent project report retry", ErrInvalid)
	}
	if p.Source == "" || p.Version < 1 || p.NextReviewMs < 0 || p.NotifiedVersion > p.Version || p.Finalized && p.Continuous {
		return fmt.Errorf("%w: project without source or revision", ErrInvalid)
	}
	if p.Remainder && (p.Finalized || p.Continuous) {
		return fmt.Errorf("%w: inconsistent project closure", ErrInvalid)
	}
	if err := p.validateCapacity(); err != nil {
		return err
	}
	handoffs := make(map[string]bool, len(p.PathHandoffs))
	for _, h := range p.PathHandoffs {
		if !p.Boxes || h.ItemID == "" || handoffs[h.ItemID] || !validExchangeID(h.ExchangeID) || h.UntilMs <= 0 ||
			!slices.Contains([]string{"", "accepted", "retasked", "refused", "expired"}, h.Resolved) {
			return fmt.Errorf("%w: invalid project exchange dependency", ErrInvalid)
		}
		handoffs[h.ItemID] = true
	}
	if p.Delivery == "" && p.DeliveryMonitor != "" || p.Delivery != "" && (!p.Boxes || !ValidProjectDeliveryMonitor(p.DeliveryMonitor) ||
		!slices.Contains([]string{"publish", "ci", "install", "health"}, p.Delivery)) {
		return fmt.Errorf("%w: unknown project delivery", ErrInvalid)
	}
	if w := p.DeliveryWatch; w != nil && (p.Delivery == "" || !strings.HasPrefix(w.Revision, w.Latest.Proof.Version+":") ||
		!w.Latest.Valid(p.Delivery, p.DeliveryMonitor, w.Latest.Proof.ObservedAtMs) || w.AlertVersion > p.Version ||
		w.InvalidatedReceipt != "" && (w.Latest.Failed == "" || w.Addressed || w.InvalidatedReceipt != w.Latest.Proof.ReceiptDigest) ||
		(w.Latest.Failed != "") != (w.Failure.Failed != "") ||
		w.Failure.Failed != "" && (w.AlertVersion <= 0 || !w.Failure.Valid(p.Delivery, p.DeliveryMonitor, w.Failure.Proof.ObservedAtMs) ||
			w.Failure.Proof.Version != w.Latest.Proof.Version || w.Failure.Proof.Scope != w.Latest.Proof.Scope ||
			w.Failure.Proof.ObservedAtMs > w.Latest.Proof.ObservedAtMs)) {
		return fmt.Errorf("%w: invalid project delivery watch", ErrInvalid)
	}
	represented := make([]bool, len(p.Needs))
	for _, page := range p.Pages {
		if !p.validNumbers(page.Numbers, projectPageSize) {
			return fmt.Errorf("%w: invalid project planning page", ErrInvalid)
		}
		for _, n := range page.Numbers {
			need := p.Needs[n-1]
			if represented[n-1] || need.Origin == "" || need.Source == "" || need.Text == "" {
				return fmt.Errorf("%w: invalid project request %d", ErrInvalid, n)
			}
			represented[n-1] = true
		}
	}
	if slices.Contains(represented, false) {
		return fmt.Errorf("%w: missing project planning page", ErrInvalid)
	}
	clear(represented)
	boards := make(map[string]bool, len(p.Groups))
	for i, g := range p.Groups {
		if !p.validNumbers(g.Numbers, projectMaxGroup) || g.Title == "" || g.Priority < 0 || g.Priority > 3 || (g.Board != "" && boards[g.Board]) || (g.VerifiedBy != "" && (g.Board == "" || g.Blocker != "")) || p.Finalized && g.VerifiedBy == "" {
			return fmt.Errorf("%w: invalid project group %d", ErrInvalid, i+1)
		}
		if g.Board != "" {
			boards[g.Board] = true
		}
		if g.Revalidations < 0 || g.Revalidations > len(g.Previous) || g.VersionChanges < 0 || g.VersionChanges > maxDevelopmentReturns+1 ||
			(g.CheckedRevision != "") != (p.Boxes && g.VerifiedBy != "") {
			return fmt.Errorf("%w: inconsistent project verification for group %d", ErrInvalid, i+1)
		}
		if g.Recheck < 0 || g.Recheck > i || g.Recheck != 0 && (p.Groups[g.Recheck-1].VerifiedBy == "" && p.Groups[g.Recheck-1].Revalidations == 0 ||
			p.Groups[g.Recheck-1].Recheck != 0 || !slices.Contains(g.After, g.Recheck)) ||
			g.Reverify != "" && (!p.Boxes || len(g.Previous) == 0 || g.Recheck != 0 || g.VerifiedBy == g.Reverify) {
			return fmt.Errorf("%w: invalid prior delivery for group %d", ErrInvalid, i+1)
		}
		if pin := g.DeliveryFollowup; pin != nil && (p.Delivery == "" || !g.checkOnly() || g.VerifiedBy != "" ||
			pin.Revision == "" || pin.ResourceGeneration <= 0 || pin.ProofID == "") {
			return fmt.Errorf("%w: invalid delivery follow-up checkout for group %d", ErrInvalid, i+1)
		}
		for _, n := range g.Numbers {
			if represented[n-1] {
				return fmt.Errorf("%w: project request %d already routed", ErrInvalid, n)
			}
			represented[n-1] = true
		}
		for _, d := range g.After {
			if d < 1 || d > i {
				return fmt.Errorf("%w: invalid project predecessor", ErrInvalid)
			}
		}
	}
	for _, page := range p.Pages {
		for _, n := range page.Numbers {
			if represented[n-1] != page.Planned || p.Finalized && !page.Planned {
				return fmt.Errorf("%w: unbalanced planning page", ErrInvalid)
			}
		}
	}
	return nil
}

// CheckProjectReferences rejects a detached ledger on recovery. A stored
// proof has to name a real verification attempt on this very board.
func (s State) CheckProjectReferences() error {
	p := s.Project
	if p == nil {
		return nil
	}
	message := s.messageIndex(p.Source)
	if message < 0 || s.Messages[message].AuthorID != s.Work.OwnerID {
		return fmt.Errorf("%w: missing project source", ErrInvalid)
	}
	for _, d := range p.Directions {
		if d.OwnerMessageID == "" {
			continue
		}
		mi := s.messageIndex(d.OwnerMessageID)
		if mi < 0 || d.Author != s.Work.OwnerID || s.Messages[mi].AuthorID != d.Author {
			return fmt.Errorf("%w: missing owner direction", ErrInvalid)
		}
	}
	items := make(map[string]int, len(s.Items))
	for i, it := range s.Items {
		items[it.ID] = i
	}
	valid := func(id string) bool { _, ok := items[id]; return id == "" || ok }
	missing := func(id string) bool { return id == "" || !valid(id) }
	for _, page := range p.Pages {
		if !valid(page.Root) || !valid(page.Organizer) || page.Planned && page.Organizer == "" || slices.ContainsFunc(page.Previous, missing) {
			return fmt.Errorf("%w: missing planning item", ErrInvalid)
		}
	}
	for _, r := range p.Reviews {
		if r.ItemID == "" || !valid(r.ItemID) || r.Version > p.Version ||
			(r.Cause == projectDeliveryFailure) != ValidProjectDeliveryMonitor(r.DeliveryFailure) {
			return fmt.Errorf("%w: missing project review", ErrInvalid)
		}
	}
	for _, g := range p.Groups {
		if !valid(g.Board) || slices.ContainsFunc(g.Previous, missing) {
			return fmt.Errorf("%w: missing project board", ErrInvalid)
		}
		if g.Reverify != "" {
			ii := s.projectOriginalVerifier(g)
			if ii < 0 || !slices.Contains(g.Previous, s.Items[ii].ParentID) {
				return fmt.Errorf("%w: unrelated prior project version", ErrInvalid)
			}
		}
		if pin := g.DeliveryFollowup; pin != nil {
			ai := s.attemptIndexByID(pin.ProofID)
			if ai < 0 || s.Attempts[ai].Result == nil {
				return fmt.Errorf("%w: missing delivery follow-up proof", ErrInvalid)
			}
			attempt := s.Attempts[ai]
			proof := attempt.Result.Delivery
			i, ok := items[attempt.ItemID]
			if !ok || !proof.SatisfiesMonitor(p.Delivery, p.DeliveryMonitor) || !strings.HasPrefix(pin.Revision, proof.Version+":") ||
				!slices.Contains(g.Previous, s.Items[s.rootIndex(i)].ParentID) {
				return fmt.Errorf("%w: unrelated delivery follow-up proof", ErrInvalid)
			}
		}
		if g.VerifiedBy == "" {
			continue
		}
		a := s.attemptIndexByID(g.VerifiedBy)
		if a < 0 || s.Attempts[a].Result == nil || !projectProof(g, s.Attempts[a].Result.Evidence) ||
			!s.Attempts[a].Result.Delivery.SatisfiesMonitor(p.Delivery, p.DeliveryMonitor) {
			return fmt.Errorf("%w: missing project evidence", ErrInvalid)
		}
		i, ok := items[s.Attempts[a].ItemID]
		if !ok || s.Items[s.rootIndex(i)].ParentID != g.Board || s.Attempts[a].Outcome != OutcomeSubmitted || s.Attempts[a].StaleConditions ||
			s.Attempts[a].ParticipantID == s.cooperator() {
			return fmt.Errorf("%w: unrelated project evidence", ErrInvalid)
		}
	}
	return nil
}

type projectInput struct {
	number   int
	control  string
	body     string
	boxes    bool
	direct   bool
	delivery string
	monitor  string
}

// projectDirective recognizes commands only on the first, unquoted line of a
// message actually from the owner. Content in a task or quoted reply is data.
func projectDirective(cmd AcceptMessageInput) projectInput {
	line, body, _ := strings.Cut(strings.TrimSpace(cmd.Text), "\n")
	normalized := strings.ToLower(strings.TrimSpace(line))
	p := projectInput{body: strings.TrimSpace(body), direct: cmd.AddressedTo == CooperatorID}
	if base, flags, ok := strings.Cut(normalized, " +"); ok && strings.HasPrefix(base, "/проект") {
		normalized = strings.TrimSpace(base)
		for flag := range strings.SplitSeq(flags, " +") {
			switch opt := strings.TrimSpace(flag); {
			case opt == "боксы":
				p.boxes = true
			case opt == "кооператор":
				p.direct = true
			case strings.HasPrefix(opt, "наблюдение=") && p.monitor == "":
				p.monitor = strings.TrimPrefix(opt, "наблюдение=")
				if p.monitor == "" {
					p.delivery = "invalid"
				}
			case strings.HasPrefix(opt, "доставка=") && p.delivery == "":
				p.delivery = strings.TrimPrefix(opt, "доставка=")
				if p.delivery == "" {
					p.delivery = "invalid"
				}
			default:
				p.delivery = "invalid"
			}
		}
	}
	if suffix, found := strings.CutPrefix(normalized, "/проект статус "); found {
		n, err := strconv.Atoi(strings.TrimPrefix(suffix, "#"))
		if err == nil && n > 0 {
			p.number = n
			normalized = "/проект статус"
		}
	}
	switch normalized {
	case "/проект", "/проект непрерывный", "вести проект непрерывно", "веди проект непрерывно":
		p.control = "continuous"
	case "/проект конечный", "/проект разовый", "веди проект до результата":
		p.control = "finite"
	case "/проект завершить", "заверши проект", "заверши работу над проектом":
		p.control = "finish"
	case "/проект стоп", "останови проект":
		p.control = "stop"
	case "/проект продолжить", "возобнови проект":
		p.control = "resume"
	case "/проект статус", "статус проекта", "как дела в проекте?", "как идёт проект?", "как идет проект?", "что с проектом?", "как там проект?":
		p.control = "status"
	case "/проект тишина", "/проект тихо":
		p.control = "quiet"
	case "/проект уведомлять":
		p.control = "notify"
	case "/проект обсудить", "/проект совет":
		p.control = "discuss"
	case "/проект цель":
		p.control = "goal"
	case "/кооператор", "/задачи", "/поручения":
		p.control = "add"
		p.direct = p.direct || normalized == "/кооператор"
	default:
		p = projectInput{body: strings.TrimSpace(cmd.Text), direct: cmd.AddressedTo == CooperatorID}
	}
	return p
}

func (s State) projectInput(cmd AcceptMessageInput) (projectInput, bool) {
	if !s.Work.Coop || s.Work.LocalOnly || s.cooperator() != CooperatorID || s.Work.RepresentativeID == "" ||
		cmd.AuthorID != s.Work.OwnerID || cmd.Origin != threadcore.OriginHuman || cmd.Reply != nil || cmd.ReplyToQuestionID != "" ||
		(cmd.AddressedTo != "" && cmd.AddressedTo != s.Work.RepresentativeID && cmd.AddressedTo != CooperatorID) {
		return projectInput{}, false
	}
	in := projectDirective(cmd)
	if in.control == "continuous" || in.control == "finite" {
		return in, true
	}
	if s.Project == nil {
		return projectInput{}, false
	}
	return in, in.control != "" || (in.body != "" && !s.shouldCoordinateOwnerFollowup(cmd))
}

func projectBullet(s string) (string, bool) {
	for _, prefix := range []string{"- [ ] ", "* [ ] ", "- ", "* ", "• "} {
		if v, ok := strings.CutPrefix(s, prefix); ok {
			return strings.TrimSpace(v), true
		}
	}
	if i := strings.IndexAny(s, ".)"); i > 0 && i < 10 && i+1 < len(s) && s[i+1] == ' ' {
		if _, err := strconv.ParseUint(s[:i], 10, 32); err == nil {
			return strings.TrimSpace(s[i+2:]), true
		}
	}
	return s, false
}

func projectLines(text string) (goal string, lines []string) {
	for line := range strings.SplitSeq(text, "\n") {
		word, bullet := projectBullet(strings.TrimSpace(line))
		if word == "" {
			continue
		}
		switch {
		case bullet:
			lines = append(lines, word)
		case len(lines) == 0:
			goal = strings.TrimSpace(goal + "\n" + word)
		default:
			lines[len(lines)-1] += "\n" + word
		}
	}
	if len(lines) == 0 && goal != "" {
		return "", []string{goal}
	}
	return goal, lines
}

func (p *Project) addNeeds(source, author, root string, texts []string) {
	var size int
	var page *ProjectPage
	for _, text := range texts {
		p.Needs = append(p.Needs, ProjectNeed{Source: source, Origin: author, Text: text})
		if page == nil || len(page.Numbers) == projectPageSize || size+len(text) > projectPageBytes {
			p.Pages = append(p.Pages, ProjectPage{Root: root})
			root = ""
			page = &p.Pages[len(p.Pages)-1]
			size = 0
		}
		page.Numbers = append(page.Numbers, len(p.Needs))
		size += len(text)
	}
	p.Finalized = false
	p.Remainder = false
}

func (s State) acceptProject(cmd AcceptMessageInput, in projectInput) (State, []Event, []Outgoing, error) {
	if in.delivery != "" || in.monitor != "" {
		switch in.delivery {
		case "publish", "ci", "install", "health":
		default:
			return s, nil, nil, fmt.Errorf("%w: unknown project option or delivery milestone", ErrInvalid)
		}
		if !ValidProjectDeliveryMonitor(in.monitor) {
			return s, nil, nil, fmt.Errorf("%w: external delivery requires +наблюдение=<sha256> of the exact approved monitor", ErrInvalid)
		}
		if !in.boxes || s.Project != nil && (s.Project.Delivery != in.delivery || s.Project.DeliveryMonitor != in.monitor) {
			return s, nil, nil, fmt.Errorf("%w: choose a fixed delivery target with +боксы at project creation", ErrInvalidTransition)
		}
	}
	if in.boxes {
		if s.Resource == nil || !s.Resource.AdmitsFolder() || !s.Work.Resources ||
			in.control != "continuous" && in.control != "finite" || s.Project != nil && !s.Project.Boxes {
			return s, nil, nil, fmt.Errorf("%w: enable task boxes at project creation inside an active Work box", ErrInvalidTransition)
		}
	}
	if in.direct && (in.control == "" || in.control == "add" || in.control == "continuous" || in.control == "finite") && in.body != "" {
		cmd.AddressedTo = CooperatorID
	} else {
		cmd.AddressedTo = s.Work.RepresentativeID
	}
	next, evs, out, err := s.acceptNew(cmd)
	if err != nil {
		return s, nil, nil, err
	}
	if next.Project == nil {
		next.Project = &Project{Source: cmd.MessageID, Boxes: in.boxes, Delivery: in.delivery, DeliveryMonitor: in.monitor}
	}
	p := next.Project
	if in.control != "status" && in.control != "discuss" {
		p.Version++
	}
	item := &next.Items[len(next.Items)-1]
	switch in.control {
	case "continuous", "finite":
		p.Continuous = in.control == "continuous"
		p.Draining, p.Remainder = false, false
		p.Finalized = false
		p.NextReviewMs = 0
	case "finish":
		p.Continuous = false
		p.Draining, p.Remainder = true, false
		p.NextReviewMs = 0
		p.Finalized = false
	case "stop":
		p.Paused = true
		p.NextReviewMs = 0
	case "resume":
		p.Paused = false
		p.ProviderHolds = nil
		p.NextReviewMs = 0
		p.Finalized = false
		p.Remainder = false
		next.resumeProject()
	case "quiet", "notify":
		p.Quiet = in.control == "quiet"
	case "goal":
		if in.body == "" {
			return s, nil, nil, fmt.Errorf("%w: state the new goal on the following line", ErrInvalid)
		}
		p.Goal = in.body
		p.Directions = append(p.Directions, ProjectDirection{Goal: p.Goal, Reason: "Изменение цели владельцем", Author: cmd.AuthorID, Seq: evs[0].Seq, OwnerMessageID: cmd.MessageID})
		in.body = ""
	}
	if p.Paused && in.control != "stop" && in.control != "status" {
		return s, nil, nil, fmt.Errorf("%w: project stopped, use /проект продолжить", ErrInvalidTransition)
	}
	goal, lines := projectLines(in.body)
	if in.control == "status" || in.control == "stop" || in.control == "resume" || in.control == "finish" || in.control == "discuss" || in.control == "quiet" || in.control == "notify" || len(lines) == 0 {
		if in.body != "" && in.control != "status" && in.control != "discuss" {
			return s, nil, nil, fmt.Errorf("%w: send a project control separately from a task", ErrInvalid)
		}
		p.Reviews = append(p.Reviews, ProjectReview{Number: in.number, ItemID: item.ID, Cause: "owner:" + in.control, Version: p.Version})
		if in.control == "stop" {
			stopped, cancelled := next.stopProject(cmd.CommandRef, cmd.Origin, MaxStopsPerStep-2)
			evs = append(evs, stopped...)
			out = append(out, cancelled...)
		}
		return next, evs, out, nil
	}
	p.attachBatch(item, evs[0].Seq, goal, lines, in.control == "continuous" || in.control == "finite")
	return next, evs, out, nil
}

// attachBatch binds a new or newly classified owner message to its original
// source. Classification must never create a second message or interpret
// quoted content as an owner control.
func (p *Project) attachBatch(item *Item, seq int64, goal string, lines []string, changeGoal bool) {
	if p.Goal == "" || goal != "" && changeGoal {
		if goal == "" {
			goal = lines[0]
		}
		p.Goal = goal
		p.Directions = append(p.Directions, ProjectDirection{Goal: goal, Reason: "Постановка владельца", Author: item.AuthorID, Seq: seq, OwnerMessageID: item.SourceMessageID})
	}
	start := len(p.Pages)
	p.addNeeds(item.SourceMessageID, item.AuthorID, item.ID, lines)
	for i := start; i < len(p.Pages); i++ {
		p.Pages[i].Scope = goal
	}
	page := &p.Pages[p.page(item.ID)]
	if item.AssigneeID == CooperatorID {
		page.Organizer = item.ID
		p.IntakeVersion = p.Version
	}
	// Keep the entire original in Messages. Each turn sees only the relevant
	// numbered subset, even when the owner supplied hundreds in a single text.
	item.Goal = p.pageGoal(*page)
}

func (p *Project) pageGoal(page ProjectPage) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Разобрать поручения проекта. Источник %s.\n", frameToken(p.Needs[page.Numbers[0]-1].Source))
	if page.Scope != "" {
		fmt.Fprintf(&b, "Условия партии: %s\n", page.Scope)
	}
	for _, n := range page.Numbers {
		fmt.Fprintf(&b, "#%d [%s] %s\n", n, frameToken(p.Needs[n-1].Origin), p.Needs[n-1].Text)
	}
	return b.String()
}
