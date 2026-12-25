package work

// ProjectPortfolio is a privacy-minimized summary of the original request ledger.
// A request appears once even when many implementation, planning or review items serve it.
type ProjectPortfolio struct {
	Version, LastProgressMs, LastReviewMs, NoticeRetryMs                                int64
	Mode, State, Delivery                                                               string
	Requested, OwnerRequests, Planned, Verified, Blocked, NeedsOwner, DeliveryConfirmed int
	Facts                                                                               [8]ProjectPortfolioFact
	FactsTruncated                                                                      bool
	CoordinatorUnavailable                                                              bool
}

// ProjectPortfolioFact identifies a ledger entry and the closed reasons affecting it.
// Number is the one-based group or planning page at the summary version.
type ProjectPortfolioFact struct {
	Source                     string
	Number, Requests, Priority int
	Blocker, OwnerDecision     string
}

// ProjectPortfolioChangedFrom reports whether project ledger facts may have changed without comparing historical entries.
// Callers also calculate the summary when a question or assignment's wait changes.
func (s State) ProjectPortfolioChangedFrom(prev State) bool {
	a, b := s.Project, prev.Project
	if a == nil {
		return false
	}
	return b == nil || a.Version != b.Version || a.LastChangeMs != b.LastChangeMs || a.LastReviewMs != b.LastReviewMs || a.NoticeRetryMs != b.NoticeRetryMs ||
		a.noticeHeld() != b.noticeHeld() || a.Finalized != b.Finalized || a.Remainder != b.Remainder || a.Paused != b.Paused || a.Continuous != b.Continuous || s.Stopped() != prev.Stopped()
}

// ProjectPortfolio summarizes the current ledger and effective blockers. A dependency on a blocked group is itself blocked.
// Project verification has already tied each verified group to independent accepted evidence and, if required, to a confirmed delivery milestone.
func (s State) ProjectPortfolio() (summary ProjectPortfolio, enabled bool) {
	p := s.Project
	if p == nil {
		return summary, false
	}
	summary = ProjectPortfolio{
		Version: p.Version, LastProgressMs: p.LastChangeMs, LastReviewMs: p.LastReviewMs, NoticeRetryMs: p.NoticeRetryMs,
		Requested: len(p.Needs), Delivery: p.Delivery, Mode: "finite", State: "active",
		CoordinatorUnavailable: p.noticeHeld(),
	}
	if p.Continuous {
		summary.Mode = "continuous"
	}
	switch {
	case s.Stopped():
		summary.State = "stopped"
	case p.Paused:
		summary.State = "paused"
	case p.Finalized:
		summary.State = "finalized"
	case p.Remainder:
		summary.State = "remainder"
	}
	for _, n := range p.Needs {
		if n.Origin == s.Work.OwnerID {
			summary.OwnerRequests++
		}
	}
	waiting := s.portfolioWaiting()
	for i, page := range p.Pages {
		if page.Planned {
			continue
		}
		state := waiting[page.Root] | waiting[page.Organizer]
		if page.Blocker != "" {
			state |= portfolioReported
		}
		summary.addPortfolioBlocker(len(page.Numbers), state)
		if state != 0 {
			summary.addPortfolioFact("planning_page", i+1, len(page.Numbers), 0, state)
		}
	}
	blocked := make([]bool, len(p.Groups))
	for i, group := range p.Groups {
		n := len(group.Numbers)
		summary.Planned += n
		if p.proofCurrent(group) {
			summary.Verified += n
			if p.Delivery != "" {
				summary.DeliveryConfirmed += n
			}
			continue
		}
		state := waiting[group.Board]
		if group.Blocker != "" || p.deliveryFailed() && group.CheckedRevision == p.ObservedRevision {
			state |= portfolioReported
		}
		for _, after := range group.After {
			if blocked[after-1] {
				state |= portfolioDependency
				break
			}
		}
		if state == 0 && p.Remainder && group.Board == "" {
			// A shared writable folder can remain reserved to a stalled
			// board. Ungranted boards require that slot before they can start.
			state = portfolioDependency
		}
		summary.addPortfolioBlocker(n, state)
		summary.addPortfolioFact("delivery_group", i+1, n, group.Priority, state)
		blocked[i] = state != 0
	}
	return summary, true
}

type portfolioBlocker uint16

const (
	portfolioReported portfolioBlocker = 1 << iota
	portfolioDependency
	portfolioOwnerQuestion
	portfolioOwnerInput
	portfolioOwnerReview
	portfolioTeamAnswer
	portfolioEffect
	portfolioContext
	portfolioCondition
	portfolioProjectPaths
	portfolioProjectExchange
	portfolioOwner = portfolioOwnerQuestion | portfolioOwnerInput | portfolioOwnerReview
)

func (summary *ProjectPortfolio) addPortfolioBlocker(n int, state portfolioBlocker) {
	if state != 0 {
		summary.Blocked += n
	}
	if state&portfolioOwner != 0 {
		summary.NeedsOwner += n
	}
}

func (s State) portfolioWaiting() map[string]portfolioBlocker {
	ownerQuestions := make(map[string]bool)
	for _, q := range s.Questions {
		if q.AnswerMessageID == "" && (q.AddressedTo == "" || q.ToPerson) {
			ownerQuestions[q.ItemID] = true
		}
	}
	items := make(map[string]Item, len(s.Items))
	for _, item := range s.Items {
		items[item.ID] = item
	}
	out := make(map[string]portfolioBlocker)
	for _, item := range s.Items {
		state := portfolioItemBlocker(item, ownerQuestions[item.ID])
		if state == 0 {
			continue
		}
		root := item
		for range len(s.Items) {
			parent := root.ParentID
			if parent == "" {
				parent = root.ReviewOf
			}
			ancestor, found := items[parent]
			if !found {
				break
			}
			root = ancestor
		}
		out[root.ID] |= state
	}
	return out
}

func portfolioItemBlocker(item Item, ownerQuestion bool) portfolioBlocker {
	if item.State == ItemStopping && item.WaitReason == WaitExecutor {
		return portfolioEffect
	}
	if item.State != ItemWaiting {
		return 0
	}
	switch item.WaitReason {
	case WaitInput:
		return portfolioOwnerInput
	case WaitReview:
		return portfolioOwnerReview
	case WaitQuestion:
		if ownerQuestion {
			return portfolioOwnerQuestion
		}
		return portfolioTeamAnswer
	case WaitExecutor:
		return portfolioEffect
	case WaitContextLimit:
		return portfolioContext
	case WaitCondition:
		return portfolioCondition
	case WaitProjectPaths:
		return portfolioProjectPaths
	case WaitProjectExchange:
		return portfolioProjectExchange
	default:
		return 0
	}
}

func (summary *ProjectPortfolio) addPortfolioFact(source string, number, requests, priority int, wait portfolioBlocker) {
	blocker, decision := portfolioReasons(wait)
	fact := ProjectPortfolioFact{Source: source, Number: number, Requests: requests, Priority: priority, Blocker: blocker, OwnerDecision: decision}
	for i, old := range summary.Facts {
		if old.Source == "" {
			summary.Facts[i] = fact
			return
		}
		if portfolioFactPriority(fact) > portfolioFactPriority(old) {
			last := summary.Facts[len(summary.Facts)-1]
			copy(summary.Facts[i+1:], summary.Facts[i:len(summary.Facts)-1])
			summary.Facts[i] = fact
			summary.FactsTruncated = summary.FactsTruncated || last.Source != ""
			return
		}
	}
	summary.FactsTruncated = true
}

func portfolioFactPriority(f ProjectPortfolioFact) int {
	priority := f.Priority
	if f.Blocker != "" {
		priority += 4
	}
	if f.OwnerDecision != "" {
		priority += 4
	}
	return priority
}

func portfolioReasons(wait portfolioBlocker) (blocker, decision string) {
	switch {
	case wait&portfolioOwnerQuestion != 0:
		return "owner_question", "answer_question"
	case wait&portfolioOwnerInput != 0:
		return "owner_input", "provide_input"
	case wait&portfolioOwnerReview != 0:
		return "review_exhausted", "review_result"
	case wait&portfolioEffect != 0:
		return "unknown_effect", ""
	case wait&portfolioContext != 0:
		return "context_limit", ""
	case wait&portfolioCondition != 0:
		return "waiting_condition", ""
	case wait&portfolioProjectPaths != 0:
		return string(WaitProjectPaths), ""
	case wait&portfolioProjectExchange != 0:
		return string(WaitProjectExchange), ""
	case wait&portfolioTeamAnswer != 0:
		return "team_question", ""
	case wait&portfolioDependency != 0:
		return "blocked_dependency", ""
	case wait&portfolioReported != 0:
		return "reported_blocker", ""
	default:
		return "", ""
	}
}
