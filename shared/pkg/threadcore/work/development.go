package work

import (
	"encoding/json"
	"io"
	"path"
	"slices"
	"strings"
)

// Development stages are frozen on the role keys of an authenticated copy. They
// confer no grants. The service cooperator remains the author of the board.
const (
	// DevelopmentPlan identifies the analyst who describes a checkable plan.
	DevelopmentPlan = "plan"
	// DevelopmentBuild identifies the reviewed implementation role.
	DevelopmentBuild = "build"
	// DevelopmentVerify identifies the independent whole-task acceptance role.
	DevelopmentVerify = "verify"
	// CodeDevelopmentPacket marks an incomplete hand-in or an out-of-order stage.
	CodeDevelopmentPacket = "development_packet"

	maxDevelopmentTasks   = 12
	maxDevelopmentReturns = 2
)

type developmentFlow struct {
	plan, build, verify string
}

func (s State) development() (developmentFlow, bool) {
	var flow developmentFlow
	if !s.Work.Coop || s.Work.LocalOnly || s.cooperator() != CooperatorID {
		return flow, false
	}
	for _, r := range s.Work.Roles {
		switch r.DevelopmentStep {
		case DevelopmentPlan:
			flow.plan = r.Key
		case DevelopmentBuild:
			flow.build = r.Key
		case DevelopmentVerify:
			flow.verify = r.Key
		}
	}
	return flow, flow.plan != "" && flow.build != "" && flow.verify != "" && s.reviewBy(flow.build) != ""
}

// board identifies only the cooperator's task handed over by the representative.
// Coordination, inbox, direct owner assignments and obligations stay independent.
func (s State) developmentBoard(it Item) bool {
	if g := s.Project.group(it.ID); g >= 0 {
		return it.AssigneeID == CooperatorID && !s.Project.Groups[g].checkOnly()
	}
	if s.Project.page(it.ID) >= 0 {
		return false
	}
	return it.internalPart() && it.RequestMessageID == "" && it.AuthorID == s.Work.RepresentativeID && it.AssigneeID == CooperatorID
}

func (s State) developmentPart(it Item) bool {
	p := s.itemIndex(it.ParentID)
	return it.internalPart() && it.MergeOf == "" && it.RequestMessageID == "" && it.AuthorID == CooperatorID && p >= 0 && s.developmentBoard(s.Items[p])
}

// The representative hands the request over once. Only a separate delegate on
// the cooperator's own board can authorize the next set of tasks (D-126, D-138).
func (s State) checkDevelopmentDelegate(pi int, parts []DelegatePart) error {
	flow, enabled := s.development()
	if !enabled || pi < 0 {
		return nil
	}
	parent := s.Items[pi]
	if parent.AssigneeID == s.Work.RepresentativeID && isAnswerRoot(parent) && (len(parts) != 1 || parts[0].TargetID != CooperatorID ||
		slices.ContainsFunc(s.Items, func(item Item) bool { return item.ParentID == parent.ID && s.developmentBoard(item) })) {
		return coded(ErrInvalidTransition, CodeDevelopmentPacket, "hand over a request once; report the existing board's result and blockers")
	}
	if !s.developmentBoard(parent) {
		return nil
	}
	if len(parent.DependsOn) == 0 {
		if len(parts) != 1 || parts[0].Role != flow.plan || parts[0].TargetID != "" || len(parts[0].After) != 0 {
			return coded(ErrInvalidTransition, CodeDevelopmentPacket, "delegate the first stage to role %q with no assignee", flow.plan)
		}
		return nil
	}
	return s.developmentStage(parent, flow).checkParts(flow, parts)
}

// developmentTask contains data only. Neither roles, recipients, item ids, shell
// commands to execute, nor permissions are taken from the model's packet.
type developmentTask struct {
	Goal  string   `json:"goal"`
	Check string   `json:"check"`
	Files []string `json:"files"`
	After []int    `json:"after,omitempty"`
}

func developmentPacket(step string, evidence []string) ([]developmentTask, error) {
	if len(evidence) < 2 {
		return nil, coded(ErrInvalid, CodeDevelopmentPacket, "submit a stage outcome and the tasks or evidence for it")
	}
	switch evidence[0] {
	case "blocked", "verified":
		if evidence[0] == "verified" && step != DevelopmentVerify || strings.TrimSpace(evidence[1]) == "" {
			return nil, coded(ErrInvalid, CodeDevelopmentPacket, "a blocker needs a reason; only acceptance can verify, with evidence")
		}
		return nil, nil
	case "plan", "changes":
		if (evidence[0] == "plan") != (step == DevelopmentPlan) || len(evidence)-1 > maxDevelopmentTasks {
			return nil, coded(ErrInvalid, CodeDevelopmentPacket, "use plan for analysis or changes for acceptance, with 1 to %d tasks", maxDevelopmentTasks)
		}
	default:
		return nil, coded(ErrInvalid, CodeDevelopmentPacket, "unknown outcome; use plan, changes, verified or blocked")
	}
	var tasks []developmentTask
	for i, entry := range evidence[1:] {
		var task developmentTask
		dec := json.NewDecoder(strings.NewReader(entry))
		dec.DisallowUnknownFields()
		if dec.Decode(&task) != nil || dec.Decode(new(any)) != io.EOF || strings.TrimSpace(task.Goal) == "" || strings.TrimSpace(task.Check) == "" ||
			len(task.Files) == 0 || strings.ContainsAny(task.Goal+task.Check, "\x00") {
			return nil, coded(ErrInvalid, CodeDevelopmentPacket, "task %d needs goal, check and relative files", i)
		}
		for j, file := range task.Files {
			file = path.Clean(strings.ReplaceAll(strings.TrimSpace(file), "\\", "/"))
			if file == "." || file == ".." || strings.HasPrefix(file, "../") || path.IsAbs(file) || strings.ContainsAny(file, ":\x00") {
				return nil, coded(ErrInvalid, CodeDevelopmentPacket, "task %d needs project-relative files or directories", i)
			}
			task.Files[j] = file
		}
		for j, dep := range task.After {
			if dep < 0 || dep >= i || slices.Contains(task.After[:j], dep) {
				return nil, coded(ErrInvalid, CodeDevelopmentPacket, "task %d must follow distinct earlier tasks, numbered from zero", i)
			}
		}
		for j, prior := range tasks {
			if !slices.Contains(task.After, j) && overlappingFiles(task.Files, prior.Files) {
				task.After = append(task.After, j)
			}
		}
		tasks = append(tasks, task)
	}
	return tasks, nil
}

func overlappingFiles(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			l, r := strings.ToLower(x)+"/", strings.ToLower(y)+"/"
			if strings.HasPrefix(l, r) || strings.HasPrefix(r, l) {
				return true
			}
		}
	}
	return false
}

// developmentReturnAuthors excludes the writers from the acceptance of a returned board.
func (s State) developmentReturnAuthors(verification Item) []string {
	flow, enabled := s.development()
	if !enabled || verification.Role != flow.verify {
		return nil
	}
	board, ok := s.Item(verification.ParentID)
	if !ok || !s.developmentBoard(board) || board.Return == nil || verification.AcceptedSeq <= board.Return.Seq {
		return nil
	}
	return s.verificationAuthors(verification, ProjectGroup{Board: board.ID}, flow, true)
}

func (s State) checkDevelopmentSubmit(ii int, cmd RecordResultInput) error {
	flow, enabled := s.development()
	if !enabled || ii < 0 {
		return nil
	}
	it := s.Items[ii]
	if s.developmentBoard(it) && (len(it.DependsOn) == 0 || len(s.developmentStage(it, flow).tasks) > 0) {
		if len(cmd.Evidence) < 2 || cmd.Evidence[0] != "blocked" || strings.TrimSpace(cmd.Evidence[1]) == "" {
			return coded(ErrInvalidTransition, CodeDevelopmentPacket, "delegate the next stage on the board, or report a concrete blocker")
		}
	}
	root := s.Items[s.rootIndex(ii)]
	if s.developmentPart(root) && root.Role == flow.build && (len(cmd.Evidence) == 0 || strings.TrimSpace(cmd.Evidence[0]) == "") {
		return coded(ErrInvalid, CodeDevelopmentPacket, "submit evidence of the implementation checks or the concrete blocker")
	}
	if s.developmentPart(root) && root.Role == flow.build && s.Project.group(root.ParentID) >= 0 {
		if len(cmd.Evidence) < 2 || (cmd.Evidence[0] != "checked" && cmd.Evidence[0] != "blocked") || strings.TrimSpace(cmd.Evidence[1]) == "" {
			return coded(ErrInvalid, CodeDevelopmentPacket, "run the planned check on the saved version after the last edit and submit [\"checked\",\"check and observed outcome including returned proof\"] or [\"blocked\",\"reason\"]")
		}
	}
	if !s.developmentPart(it) || it.Role != flow.plan && it.Role != flow.verify {
		return nil
	}
	step := DevelopmentPlan
	if it.Role == flow.verify {
		step = DevelopmentVerify
		if slices.Contains(s.developmentReturnAuthors(it), it.AssigneeID) {
			return coded(ErrInvalidTransition, CodeDevelopmentPacket, "a writer cannot independently verify the returned board")
		}
	}
	_, err := developmentPacket(step, cmd.Evidence)
	return err
}

// developmentStage describes the current accepted evidence. It never writes
// tasks, chooses a participant or calls an action on behalf of the cooperator.
type developmentStage struct {
	outcome string
	sources []string
	tasks   []developmentTask
}

func (s State) developmentStage(board Item, flow developmentFlow) developmentStage {
	var next developmentStage
	if !s.depsDone(board) || s.Stopped() {
		return next
	}
	latest, sources := s.developmentReturnSources(board, flow)
	if latest < 0 {
		return next
	}
	if returned := board.Return; returned != nil && len(sources) == 2 && returned.Seq > s.Items[latest].AcceptedSeq {
		return developmentStage{
			outcome: "returned", sources: sources,
			tasks: []developmentTask{{Goal: returned.Reason, Check: returned.Reason}},
		}
	}
	ai := s.standingAttempt(latest)
	if ai < 0 || s.Attempts[ai].StaleConditions || s.Attempts[ai].Result == nil {
		return next
	}
	evidence := s.Attempts[ai].Result.Evidence
	step := DevelopmentPlan
	source := s.Items[latest]
	if source.Role == flow.verify {
		step = DevelopmentVerify
	}
	tasks, err := developmentPacket(step, evidence)
	if err != nil {
		return next
	}
	next.outcome = evidence[0]
	if len(tasks) == 0 {
		return next
	}
	if step == DevelopmentVerify && s.developmentReturns(flow, board.ID) >= maxDevelopmentReturns {
		return next
	}
	next.tasks = tasks
	next.sources = sources
	return next
}

// developmentReturnSources finds the accepted plan and its latest independently accepted verification.
func (s State) developmentReturnSources(board Item, flow developmentFlow) (latest int, sources []string) {
	latest = -1
	planID := ""
	for _, id := range board.DependsOn {
		i := s.itemIndex(id)
		if i < 0 || !s.developmentPart(s.Items[i]) || s.Items[i].State != ItemDone {
			return -1, nil
		}
		it := s.Items[i]
		switch it.Role {
		case flow.plan:
			planID = it.ID
		case flow.verify:
		default:
			continue
		}
		if latest < 0 || it.AcceptedSeq > s.Items[latest].AcceptedSeq {
			latest = i
		}
	}
	if latest < 0 || planID == "" {
		return -1, nil
	}
	sources = []string{planID}
	if s.Items[latest].ID != planID {
		sources = append(sources, s.Items[latest].ID)
	}
	return latest, sources
}

// A D-212 group has its own correction budget. Legacy boards continue to share
// their Work budget, including completed non-project boards. The
// order of ids in afterItems belongs to the cooperator.
func (s State) developmentReturns(flow developmentFlow, boardID string) int {
	project := s.Project.group(boardID) >= 0
	count := 0
	for _, it := range s.Items {
		if it.Role != flow.verify || !s.developmentPart(it) || (project && it.ParentID != boardID) || (!project && s.Project.group(it.ParentID) >= 0) {
			continue
		}
		for _, id := range it.After {
			if i := s.itemIndex(id); i >= 0 && s.Items[i].Role == flow.verify {
				count++
				break
			}
		}
	}
	return count
}

func (stage developmentStage) checkParts(flow developmentFlow, parts []DelegatePart) error {
	if len(stage.tasks) == 0 {
		return coded(ErrInvalidTransition, CodeDevelopmentPacket, "no accepted plan or findings to delegate; check the board and report the outcome or blocker")
	}
	if len(parts) != len(stage.tasks)+1 {
		return coded(ErrInvalidTransition, CodeDevelopmentPacket, "delegate %d tasks and one final acceptance together", len(stage.tasks))
	}
	for i, part := range parts {
		for _, id := range stage.sources {
			if !slices.Contains(part.After, id) {
				return coded(ErrInvalidTransition, CodeDevelopmentPacket, "part %d needs afterItems containing %q", i, id)
			}
		}
		if i == len(stage.tasks) {
			if part.Role != flow.verify || part.TargetID != "" {
				return coded(ErrInvalidTransition, CodeDevelopmentPacket, "post the final part to role %q without an assignee", flow.verify)
			}
			for j, build := range parts[:i] {
				if !slices.Contains(part.After, build.ChildItemID) {
					return coded(ErrInvalidTransition, CodeDevelopmentPacket, "final acceptance must follow part %d", j)
				}
			}
			continue
		}
		task := stage.tasks[i]
		if part.Role != flow.build || part.TargetID != "" {
			return coded(ErrInvalidTransition, CodeDevelopmentPacket, "post part %d to role %q without an assignee", i, flow.build)
		}
		if !strings.Contains(part.Goal, task.Check) || slices.ContainsFunc(task.Files, func(file string) bool { return !strings.Contains(part.Goal, file) }) {
			return coded(ErrInvalidTransition, CodeDevelopmentPacket, "give part %d its files and check from the accepted result", i)
		}
		for _, dep := range task.After {
			if !slices.Contains(part.After, parts[dep].ChildItemID) {
				return coded(ErrInvalidTransition, CodeDevelopmentPacket, "part %d must follow part %d because of dependencies or overlapping writes", i, dep)
			}
		}
	}
	return nil
}

// developmentAssignment excludes a direct request to a specialist outside the
// cooperator's board. Review and repair attempts inherit the reviewed part.
func (s State) developmentAssignment(ii int) bool {
	if _, enabled := s.development(); !enabled {
		return false
	}
	item := s.Items[ii]
	if item.AssigneeID == CooperatorID {
		return s.developmentBoard(item) || item.Kind == ItemKindCoordination
	}
	if item.ReviewOf != "" {
		ii = s.itemIndex(item.ReviewOf)
		if ii < 0 {
			return false
		}
	}
	return s.developmentPart(s.Items[s.rootIndex(ii)])
}
