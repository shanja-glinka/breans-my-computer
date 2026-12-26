package work

import (
	"encoding/hex"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// ProjectMerge pins the two versions and the conflict paths of a task that combines finished changes.
type ProjectMerge struct {
	VerifierItemID     string
	ResourceGeneration int64
	PartHead           string
	OtherHead          string
	Files              []string
}

// OpenMergeInput reports a conflict found by the computer while preparing a verifier's checkout.
type OpenMergeInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	MergeItemID        string
	PartItemID         string
	OtherItemID        string
	PartHead           string
	OtherHead          string
	Files              []string
	ResourceGeneration int64
}

// ProjectMergeCheck records the computer's inspection of the pinned merge at submission.
type ProjectMergeCheck struct {
	PartHead   string
	OtherHead  string
	Unresolved []string
}

// OpenMerge suspends a current verifier and delegates repair of its isolated lane without reopening a finished part.
func (s State) OpenMerge(cmd OpenMergeInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.Origin != threadcore.OriginSystem {
		return s, nil, nil, fmt.Errorf("%w: only the computer opens a project merge", ErrForbidden)
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 || s.disposition(ai) != threadcore.DispositionJudge {
		return s, nil, nil, projectError("project_attempt_unavailable")
	}
	vi := s.itemIndex(s.Attempts[ai].ItemID)
	verify := s.Items[vi]
	if s.Stopped() || s.Project == nil || s.Project.Paused || !s.ProjectComposes(verify.ID) || verify.kind() != ItemKindTask ||
		verify.FixOf != "" || verify.MergeOf != "" || s.Resource == nil || !s.Resource.AdmitsFolder() ||
		cmd.ResourceGeneration <= 0 || s.Resource.Generation != cmd.ResourceGeneration {
		return s, nil, nil, projectError("project_attempt_unavailable")
	}
	if cmd.MergeItemID == "" || s.itemIndex(cmd.MergeItemID) >= 0 {
		return s, nil, nil, projectError("a project merge needs an unused item id")
	}
	if !projectCommitID(cmd.PartHead) || len(cmd.PartHead) != len(cmd.OtherHead) ||
		!projectCommitID(cmd.OtherHead) || strings.EqualFold(cmd.PartHead, cmd.OtherHead) {
		return s, nil, nil, projectError("a project merge needs two distinct commit ids")
	}
	files, err := projectMergeFiles(cmd.Files)
	if err != nil {
		return s, nil, nil, err
	}
	merges := 0
	for _, task := range s.Items {
		if task.MergeOf != "" && task.Merge != nil && task.Merge.VerifierItemID == verify.ID {
			merges++
		}
	}
	if merges >= 2 {
		return s, nil, nil, projectError("project_box_conflict")
	}
	pi := s.projectMergePart(verify, cmd.PartItemID)
	if pi < 0 {
		return s, nil, nil, projectError("a project merge needs a finished part of this verification lane")
	}
	part := s.Items[pi]
	otherGoal := verify.Goal
	if cmd.OtherItemID != "" {
		oi := s.itemIndex(cmd.OtherItemID)
		if oi < 0 || oi == pi || s.Items[oi].State != ItemDone || s.Project.group(s.Items[oi].ParentID) < 0 {
			return s, nil, nil, projectError("the other version must belong to a finished project part")
		}
		otherGoal = s.Items[oi].Goal
	}
	role, holder := s.takeoverHolder(part.Role, verify.AssigneeID)
	if holder == "" {
		author := s.Attempts[s.standingAttempt(pi)]
		holder, role = author.ParticipantID, author.Snapshot.Role
		if role == "" {
			role = part.Role
		}
		role, err = s.roleFor(holder, role, "")
		p, known := s.participant(holder)
		if err != nil || !known || p.kind().Service() || holder == verify.AssigneeID {
			return s, nil, nil, projectError("the project merge needs an author independent of its verifier")
		}
	}
	next := s.clone()
	next.Attempts[ai].Outcome = OutcomeSuspended
	waiting := &next.Items[vi]
	waiting.State, waiting.WaitReason, waiting.WaitDetail = ItemWaiting, WaitDependency, ""
	waiting.DependsOn = append(waiting.DependsOn, cmd.MergeItemID)
	waiting.RenewSession = true
	waiting.Revision++
	evs := []Event{newEvent(&next, EventItemWaiting, waiting.ID, cmd.CommandRef, cmd.Origin)}
	accepted := newEvent(&next, EventItemAccepted, cmd.MergeItemID, cmd.CommandRef, cmd.Origin)
	next.Items = append(next.Items, Item{
		ID: cmd.MergeItemID, WorkID: s.Work.ID, AuthorID: CooperatorID, LeadID: part.LeadID, AddressedTo: holder,
		ParentID: verify.ParentID, SourceMessageID: part.SourceMessageID, State: ItemAccepted, Revision: 1, AcceptedSeq: accepted.Seq,
		Goal: projectMergeGoal(part.Goal, otherGoal, files), MergeOf: part.ID,
		Merge: &ProjectMerge{
			VerifierItemID: verify.ID, ResourceGeneration: cmd.ResourceGeneration,
			PartHead: strings.ToLower(cmd.PartHead), OtherHead: strings.ToLower(cmd.OtherHead), Files: files,
		},
	})
	evs = append(evs, accepted, assignTo(&next, len(next.Items)-1, holder, role, cmd.CommandRef, cmd.Origin))
	return next, evs, nil, nil
}

// projectMergePart resolves the finished writing part in the verifier's own lane.
func (s State) projectMergePart(verify Item, requested string) int {
	key, _ := s.ProjectBox(verify.ID)
	found := -1
	flow, dev := s.development()
	for _, id := range verify.After {
		i := s.itemIndex(id)
		if i < 0 || requested != "" && id != requested {
			continue
		}
		part := s.Items[i]
		lane, integrate := s.ProjectBox(id)
		if part.ParentID != verify.ParentID || !part.internalPart() || part.MergeOf != "" || !s.passed(i) || !s.reviewClear(i) ||
			s.standingAttempt(i) < 0 || lane != key || integrate || dev && part.Role != flow.build {
			continue
		}
		if found < 0 || part.AcceptedSeq > s.Items[found].AcceptedSeq {
			found = i
		}
	}
	return found
}

// projectCommitID accepts full Git commit identifiers rather than revision expressions.
func projectCommitID(id string) bool {
	if len(id) != 40 && len(id) != 64 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

// projectMergeFiles admits unique repository-relative paths without rewriting names read from Git.
func projectMergeFiles(files []string) ([]string, error) {
	if len(files) == 0 || len(files) > MaxEvidenceItems {
		return nil, projectError("a project merge needs between 1 and %d conflict paths", MaxEvidenceItems)
	}
	out := make([]string, 0, len(files))
	for _, file := range files {
		if file == "" || file == "." || file == ".." || path.IsAbs(file) || path.Clean(file) != file ||
			strings.HasPrefix(file, "../") || strings.ContainsAny(file, ":\\") || len(file) > MaxEvidenceBytes ||
			strings.IndexFunc(file, unicode.IsControl) >= 0 ||
			slices.ContainsFunc(strings.Split(file, "/"), func(part string) bool { return strings.EqualFold(part, ".git") }) {
			return nil, projectError("a project merge needs repository-relative conflict paths")
		}
		if !slices.Contains(out, file) {
			out = append(out, file)
		}
	}
	return out, nil
}

// projectMergeGoal names the conflicted files and the two pieces of work to preserve.
func projectMergeGoal(first, other string, files []string) string {
	title, more := "Combine two finished changes: ", " and %d more"
	if strings.ContainsFunc(first, func(r rune) bool { return unicode.In(r, unicode.Cyrillic) }) {
		title, more = "Свести две готовые правки: ", " и ещё %d"
	}
	title += strings.Join(files[:min(3, len(files))], ", ")
	if len(files) > 3 {
		title += fmt.Sprintf(more, len(files)-3)
	}
	first, _ = clipText(first, contextParentCap)
	other, _ = clipText(other, contextParentCap)
	return title + "\n\nGit found conflicting changes while preparing independent verification. Preserve both changes. " +
		"Resolve the conflict markers and any companion conflict files before submitting.\n\n" +
		"Goal of the isolated change:\n" + first + "\n\nGoal of the other work:\n" + other
}

// projectMergePartIndex returns the original writing part of a merge task with a valid same-board binding.
func (s State) projectMergePartIndex(it Item) int {
	if it.Merge == nil || it.MergeOf == "" || s.Resource == nil || s.Resource.Generation != it.Merge.ResourceGeneration {
		return -1
	}
	if !projectCommitID(it.Merge.PartHead) || len(it.Merge.PartHead) != len(it.Merge.OtherHead) ||
		!projectCommitID(it.Merge.OtherHead) || strings.EqualFold(it.Merge.PartHead, it.Merge.OtherHead) {
		return -1
	}
	i := s.itemIndex(it.MergeOf)
	v := s.itemIndex(it.Merge.VerifierItemID)
	if i < 0 || v < 0 || !s.Items[i].internalPart() || s.Items[i].MergeOf != "" || s.Items[i].ParentID != it.ParentID ||
		s.Items[v].ParentID != it.ParentID || !slices.Contains(s.Items[v].DependsOn, it.ID) {
		return -1
	}
	return i
}

// checkProjectMergeSubmission requires a computer check of both pinned commits and all unresolved conflict files.
func (s State) checkProjectMergeSubmission(it Item, cmd RecordResultInput) error {
	pin, check := it.Merge, cmd.MergeCheck
	if cmd.ServiceAction != "" || s.Project == nil || !s.Project.Boxes || s.projectMergePartIndex(it) < 0 || check == nil ||
		check.PartHead != pin.PartHead || check.OtherHead != pin.OtherHead {
		return projectError("project_merge_check_missing")
	}
	if len(check.Unresolved) > 0 {
		return projectError("project_merge_markers_left")
	}
	return nil
}
