package work

import (
	"fmt"
	"slices"
)

// DispatchInstruction bounds the bridge field, not the underlying assignment.
// A numbered project page can be longer than the original 64 KiB message.
// Preserve the complete, versioned item_goal for paged reads by the assignee.
func (it Item) DispatchInstruction() string {
	if len(it.Goal) <= MaxTextBytes {
		return it.Goal
	}
	const hint = "Partial assignment. Before acting, read the full item_goal for the current item with work_read read_source, following every page.\n"
	prefix, _ := clipText(it.Goal, MaxTextBytes-len(hint))
	return hint + prefix
}

// Project is the durable, owner-enabled project of one Work. The Work journal
// remains the authority for participants, attempts, reviews and permissions.
// Numbers in the project are stable one-based positions, never model-defined IDs.
type Project struct {
	LastReviewMs int64
	LastReportMs int64
	Paused       bool
	Source       string
	Continuous   bool
	Draining     bool
	Remainder    bool
	Quiet        bool
	Boxes        bool
	// A verifier opening an implementation can compose a new version even
	// when it subsequently fails. Earlier checks are then only historical.
	CompositionPending bool
	ObservedRevision   string
	Delivery           string
	DeliveryMonitor    string
	DeliveryWatch      *ProjectDeliveryWatch `json:",omitempty"`
	Goal               string
	Needs              []ProjectNeed
	Pages              []ProjectPage
	Groups             []ProjectGroup
	Directions         []ProjectDirection
	Reviews            []ProjectReview
	ProviderHolds      []ProjectProviderHold `json:",omitempty"`
	PathHandoffs       []ProjectPathHandoff  `json:",omitempty"`
	NextReviewMs       int64
	LastChangeMs       int64
	NotifiedVersion    int64
	// A scheduled review is not a notification. Keep failed mandatory
	// reports pending until a visible answer reaches the durable journal.
	NoticeRetryMs  int64
	NoticeVersion  int64
	NoticeFailure  string
	NoticeFailures int
	// LostNotice names an unconfirmed turn, never a request to repeat it.
	// The next automatic review can only report its own current observations.
	LostNotice    string
	IntakeVersion int64
	AlertVersion  int64
	LastStallMs   int64
	Version       int64
	Finalized     bool
}

// ProjectNeed identifies an immutable condition of a request. Separate entries
// survive grouping, even for equal text. Origin is its human or agent author.
type ProjectNeed struct {
	Source string
	Origin string
	Text   string
}

// ProjectPage is a bounded set of requests given to the cooperator for planning.
type ProjectPage struct {
	Unavailable []string `json:",omitempty"`
	Root        string
	Organizer   string
	Numbers     []int
	Planned     bool
	Blocker     string
	Scope       string
	Previous    []string
}

// ProjectGroup records the cooperator's execution decision for one delivery.
// After refers to earlier groups. Board is set when the group is dispatched.
type ProjectGroup struct {
	Unavailable []string `json:",omitempty"`
	Numbers     []int
	Title       string
	Reason      string
	After       []int
	// Recheck names a previously accepted group to examine before another
	// implementation. A new condition still needs its own fresh observation.
	Recheck int
	// Reverify retains the original verification attempt of this same group
	// if the integrated checkout changed before its report reached the owner.
	Reverify   string
	Priority   int
	Board      string
	Blocker    string
	VerifiedBy string
	Previous   []string
	// CheckedRevision is the host's commit and tree digest. Reopening a
	// successful check after composition is not a failed implementation.
	CheckedRevision  string
	Revalidations    int
	VersionChanges   int
	DeliveryFollowup *ProjectDeliveryCheckout `json:",omitempty"`
}

// ProjectDirection is a dated change of course with explicit provenance.
type ProjectDirection struct {
	Goal           string
	Reason         string
	Author         string
	Seq            int64
	OwnerMessageID string
}

// ProjectReview binds a representative's initiative or requested update to its
// cause. The record never acts as a message written by the owner.
type ProjectReview struct {
	OpenedMs        int64
	CompletedMs     int64
	Unconfirmed     bool
	RecoveryOf      string
	StatusChanged   bool
	DeliveryFailure string `json:",omitempty"`
	Number          int
	ItemID          string
	Cause           string
	Version         int64
}

func (p *Project) clone() *Project {
	if p == nil {
		return nil
	}
	n := *p
	if p.DeliveryWatch != nil {
		watch := *p.DeliveryWatch
		n.DeliveryWatch = &watch
	}
	n.Needs = slices.Clone(p.Needs)
	n.Directions = slices.Clone(p.Directions)
	n.Reviews = slices.Clone(p.Reviews)
	n.ProviderHolds = slices.Clone(p.ProviderHolds)
	n.PathHandoffs = slices.Clone(p.PathHandoffs)
	n.Pages = slices.Clone(p.Pages)
	for i := range n.Pages {
		n.Pages[i].Unavailable = slices.Clone(n.Pages[i].Unavailable)
		n.Pages[i].Numbers = slices.Clone(n.Pages[i].Numbers)
		n.Pages[i].Previous = slices.Clone(n.Pages[i].Previous)
	}
	n.Groups = slices.Clone(p.Groups)
	for i := range n.Groups {
		g := &n.Groups[i]
		if g.DeliveryFollowup != nil {
			checkout := *g.DeliveryFollowup
			g.DeliveryFollowup = &checkout
		}
		g.Unavailable = slices.Clone(g.Unavailable)
		g.Numbers = slices.Clone(g.Numbers)
		g.After = slices.Clone(g.After)
		g.Previous = slices.Clone(g.Previous)
	}
	return &n
}

func (p *Project) group(board string) int {
	if p != nil && board != "" {
		for i := range p.Groups {
			if p.Groups[i].Board == board {
				return i
			}
		}
	}
	return -1
}

func (p *Project) page(item string) int {
	if p != nil && item != "" {
		for i := range p.Pages {
			if p.Pages[i].Organizer == item || p.Pages[i].Root == item {
				return i
			}
		}
	}
	return -1
}

// organizer reports whether the item is the organization board of a project page.
func (p *Project) organizer(itemID string) bool {
	return p != nil && itemID != "" && slices.ContainsFunc(p.Pages, func(page ProjectPage) bool {
		return page.Organizer == itemID
	})
}

func (p *Project) review(item string) int {
	if p != nil && item != "" {
		for i := range slices.Backward(p.Reviews) {
			if p.Reviews[i].ItemID == item {
				return i
			}
		}
	}
	return -1
}

// ProjectBox resolves an attempt's isolated working tree from its recorded
// board, never from role instructions or a supplied path. Reviewed fixes use
// the author's tree. Only whole-group acceptance composes it into the Work box.
func (s State) ProjectBox(itemID string) (key string, integrate bool) {
	if s.Project == nil || !s.Project.Boxes {
		return "", false
	}
	i := s.itemIndex(itemID)
	if i < 0 {
		return "", false
	}
	if review := s.Items[i].ReviewOf; review != "" {
		i = s.itemIndex(review)
		if i < 0 {
			return "", false
		}
	}
	part := s.Items[s.rootIndex(i)]
	if part.MergeOf != "" {
		pi := s.projectMergePartIndex(part)
		if pi < 0 {
			return "", false
		}
		key, integrate := s.ProjectBox(s.Items[pi].ID)
		if integrate {
			return "", false
		}
		return key, false
	}
	group := s.Project.group(part.ParentID)
	if group < 0 {
		return "", false
	}
	if current := s.Project.Groups[group]; current.checkOnly() {
		i := s.projectOriginalVerifier(current)
		if i < 0 {
			return "", false
		}
		// Re-open the already integrated lane, never create a new writer. The
		// host revalidates the current integrated revision before acceptance.
		part = s.Items[i]
	}
	flow, ok := s.development()
	if !ok {
		// In an explicitly isolated custom team all implementation parts are
		// siblings. Only the independent last part may depend on them.
		return fmt.Sprintf("%d:%s:", len(part.ParentID), part.ParentID), len(part.After) > 0
	}
	if part.Role != flow.build && part.Role != flow.verify {
		return "", false
	}
	// A correction is tied to its preceding findings, regardless of event timing.
	correction := s.projectCorrection(part, flow)
	return fmt.Sprintf("%d:%s:%s", len(part.ParentID), part.ParentID, correction), part.Role == flow.verify
}

func (s State) projectCorrection(part Item, flow developmentFlow) string {
	var latest int64
	var source string
	for _, id := range part.After {
		if i := s.itemIndex(id); i >= 0 && s.Items[i].Role == flow.verify && s.Items[i].AcceptedSeq > latest {
			latest = s.Items[i].AcceptedSeq
			source = id
		}
	}
	return source
}

// projectPathHeld orders competing groups by the first posted implementation
// in their accepted plans. A writer keeps its paths through review, fixes and
// integration. Compare whole plans to avoid two groups each holding a file the
// other needs. The scheduler checks before allocating a holder and at start.
func (s State) projectPathHeld(it Item) bool {
	if s.Project == nil || !s.Project.Boxes {
		return false
	}
	flow, dev := s.development()
	if !dev {
		flow = developmentFlow{}
	}
	if it.ReviewOf != "" || it.MergeOf == "" && (flow.build == "" || it.Role != flow.build) {
		return false
	}
	if it.FixOf != "" {
		if i := s.itemIndex(it.ParentID); i >= 0 {
			it = s.Items[i]
		}
	}
	if s.Project.group(it.ParentID) < 0 {
		return false
	}
	order := make(map[string]int64)
	var own []string
	for _, writer := range s.Items {
		if !projectPathWriter(writer, flow) {
			continue
		}
		if seq, ok := order[writer.ParentID]; !ok || writer.AcceptedSeq < seq {
			order[writer.ParentID] = writer.AcceptedSeq
		}
		if writer.ParentID == it.ParentID {
			own = append(own, s.ProjectBuildFiles(writer.ID)...)
		}
	}
	for _, writer := range s.Items {
		if !projectPathWriter(writer, flow) || writer.ParentID == it.ParentID {
			continue
		}
		j := s.Project.group(writer.ParentID)
		if j < 0 {
			continue
		}
		g := s.Project.Groups[j]
		if g.VerifiedBy != "" || g.Blocker != "" && s.safeProjectRetry(g.Board) {
			continue
		}
		earlier := order[writer.ParentID] < order[it.ParentID]
		active := it.MergeOf != "" && (writer.State == ItemRunning || writer.State == ItemStopping)
		if (earlier || active) && overlappingFiles(own, s.ProjectBuildFiles(writer.ID)) {
			return true
		}
	}
	return false
}

// projectPathWriter includes merge tasks that extend a lane's reserved paths.
func projectPathWriter(it Item, flow developmentFlow) bool {
	return it.internalPart() && (it.MergeOf != "" || flow.build != "" && it.Role == flow.build)
}

// ProjectBuildFiles returns the approved paths of the task at its original
// position in the accepted Development plan (or the latest correction).
// The builder's prose, its handoff and a reviewer's text grant no paths.
func (s State) ProjectBuildFiles(itemID string) []string {
	task, _ := s.projectBuildTask(itemID, false)
	return task.Files
}

func (s State) projectBuildTask(itemID string, forReservation bool) (developmentTask, bool) {
	if s.Project == nil || !s.Project.Boxes {
		return developmentTask{}, false
	}
	flow, dev := s.development()
	i := s.itemIndex(itemID)
	if i < 0 || s.Items[i].ReviewOf != "" {
		return developmentTask{}, false
	}
	part := s.Items[s.rootIndex(i)]
	if part.MergeOf != "" {
		pi := s.projectMergePartIndex(part)
		if pi < 0 || s.Project.group(part.ParentID) < 0 {
			return developmentTask{}, false
		}
		task, ok := s.projectBuildTask(s.Items[pi].ID, forReservation)
		if dev && !ok {
			return developmentTask{}, false
		}
		files, err := projectMergeFiles(part.Merge.Files)
		if err != nil {
			return developmentTask{}, false
		}
		task.Files = slices.Concat(task.Files, files)
		slices.Sort(task.Files)
		task.Files = slices.Compact(task.Files)
		return task, true
	}
	if !dev {
		return developmentTask{}, false
	}
	if part.Role != flow.build || s.Project.group(part.ParentID) < 0 || !s.developmentPart(part) {
		return developmentTask{}, false
	}
	source := s.projectCorrection(part, flow)
	step := DevelopmentVerify
	if source == "" {
		step = DevelopmentPlan
		for _, id := range part.After {
			if a := s.itemIndex(id); a >= 0 && s.Items[a].Role == flow.plan && s.Items[a].ParentID == part.ParentID {
				source = id
				break
			}
		}
	}
	si := s.itemIndex(source)
	if si < 0 || s.Items[si].State != ItemDone || s.Items[si].ParentID != part.ParentID {
		return developmentTask{}, false
	}
	ai := s.standingAttempt(si)
	if ai < 0 || s.Attempts[ai].Result == nil || (s.Attempts[ai].StaleConditions && !forReservation) {
		return developmentTask{}, false
	}
	tasks, err := developmentPacket(step, s.Attempts[ai].Result.Evidence)
	if err != nil {
		return developmentTask{}, false
	}
	slot := part
	for remaining := len(s.Items); slot.Replaces != ""; remaining-- {
		i := s.itemIndex(slot.Replaces)
		if remaining == 0 || i < 0 || s.Items[i].ParentID != part.ParentID || s.Items[i].Role != part.Role {
			return developmentTask{}, false
		}
		slot = s.Items[i]
	}
	index := 0
	for _, prior := range s.Items {
		if prior.ParentID == part.ParentID && prior.Role == flow.build && prior.Replaces == "" && prior.MergeOf == "" &&
			prior.AcceptedSeq < slot.AcceptedSeq && s.projectCorrection(prior, flow) == s.projectCorrection(part, flow) {
			index++
		}
	}
	if index >= len(tasks) {
		return developmentTask{}, false
	}
	return tasks[index], true
}

// A batch must never wait for the review it is itself holding or combine
// evidence from different working trees.
func (s State) separateProjectBatch(previous []int, current int) bool {
	it := s.Items[current]
	for _, j := range previous {
		if slices.Contains(it.After, s.Items[j].ID) {
			return true
		}
	}
	first := s.Items[previous[0]]
	if flow, dev := s.development(); dev {
		return it.Role == flow.verify || first.Role == flow.verify
	}
	return false
}
