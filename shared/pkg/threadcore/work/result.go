package work

import (
	"fmt"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// The result of a work (D-224 items 5 and 6): what the copy of the project holds that the folder of the owner does not, and whether it was
// transferred there. Git on the computer is the source of the truth; the record is the last answer of git, kept so that the site shows it.

// States of a result.
const (
	// ResultNone is a copy that holds nothing to transfer and nothing transferred.
	ResultNone = ""
	// ResultReady is a result that waits for the owner.
	ResultReady = "ready"
	// ResultApplied is a result that is in the folder of the owner.
	ResultApplied = "applied"
	// ResultReturned is a result the owner took back.
	ResultReturned = "returned"
	// ResultBlocked is a result that cannot be transferred now; the reason says why.
	ResultBlocked = "blocked"
)

// Reasons of a result and of a refused transfer or return.
const (
	// ResultTeamWorking is a team that has not finished: the result is judged when it has.
	ResultTeamWorking = "team_working"
	// ResultLocalChanges are files the owner changed and did not save in git, or new files that stand in the way.
	ResultLocalChanges = "local_changes"
	// ResultConflict are files the owner changed in the same places after the copy was made.
	ResultConflict = "conflict"
	// ResultDetachedHead is a folder whose HEAD names no branch.
	ResultDetachedHead = "detached_head"
	// ResultOperationOpen is a merge, a rebase or another operation the owner has not finished in the folder.
	ResultOperationOpen = "operation_in_progress"
	// ResultFolderMissing is a folder of the owner that is gone or is another repository now.
	ResultFolderMissing = "folder_missing"
	// ResultCopyUnfinished is a copy whose files git cannot take as they are, such as a merge left open in it.
	ResultCopyUnfinished = "copy_unfinished"
	// ResultRepositoryUnsupported is a repository whose settings name a merge program of its own.
	ResultRepositoryUnsupported = "repository_unsupported"
	// ResultFilteredFiles are files that a program of the owner converts on the way to the disk, such as Git LFS.
	ResultFilteredFiles = "filtered_files"
	// ResultSecretFiles are files that look like secrets in the commits of the copy: a transfer would put them into the history of the project.
	ResultSecretFiles = "secret_files"
	// ResultGitRefused is a refusal of git no other word names.
	ResultGitRefused = "git_refused"
	// ResultChanged is a command that was given for another version of the result.
	ResultChanged = "result_changed"
	// ResultNothing is a command with nothing to transfer or to return.
	ResultNothing = "nothing_to_do"
	// ResultNoCopy is a work whose result lies in no copy.
	ResultNoCopy = "no_copy"
)

// BoxResult is the record of the result of a work. Folder is the name of the folder of the owner, never its path. Paths are the files Reason
// speaks of, one per line. The value is comparable, as the resource it belongs to.
type BoxResult struct {
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	Version   string `json:"version,omitempty"`
	Folder    string `json:"folder,omitempty"`
	Paths     string `json:"paths,omitempty"`
	Files     int    `json:"files,omitempty"`
	Added     int    `json:"added,omitempty"`
	Removed   int    `json:"removed,omitempty"`
	CanApply  bool   `json:"canApply,omitempty"`
	CanReturn bool   `json:"canReturn,omitempty"`
	// Page tells that the result has a page index.html to open on the computer, Shot that the computer holds a picture of a page a check looked at.
	Page bool `json:"page,omitempty"`
	Shot bool `json:"shot,omitempty"`
}

// RecordBoxResult records the result of the copy as git has it now. The same result again changes nothing.
func (s State) RecordBoxResult(ref string, r BoxResult) (State, []Event, []Outgoing, error) {
	if err := s.resourceBegin(ref, threadcore.OriginSystem); err != nil {
		return s, nil, nil, err
	}
	switch r.State {
	case ResultNone, ResultReady, ResultApplied, ResultReturned, ResultBlocked:
	default:
		return s, nil, nil, fmt.Errorf("%w: unknown state of a result", ErrInvalid)
	}
	if strings.Contains(r.Folder, "/") {
		return s, nil, nil, fmt.Errorf("%w: a result names a folder, not a path", ErrInvalid)
	}
	if s.Resource.Result == r {
		return s, nil, nil, nil
	}
	next := s.clone()
	next.Resource.Result = r
	return next, []Event{newEvent(&next, EventResourceResult, "", ref, threadcore.OriginSystem)}, nil, nil
}

// TeamFinished reports whether the team has nothing left to do: every task is done, stopped or failed, or is an answer handed in to the person,
// and no turn of a task runs. A work without a task has not started.
func (s State) TeamFinished() bool {
	tasks := false
	for i := range s.Items {
		it := s.Items[i]
		if it.kind().SelfClosing() {
			continue
		}
		tasks = true
		switch it.State {
		case ItemDone, ItemStopped, ItemFailed, ItemSplitInto:
		case ItemSubmitted:
			if !isAnswerRoot(it) {
				return false
			}
		default:
			return false
		}
	}
	for i := range s.Attempts {
		if s.Attempts[i].Outcome != OutcomeOpen {
			continue
		}
		if ii := s.itemIndex(s.Attempts[i].ItemID); ii < 0 || !s.Items[ii].kind().SelfClosing() {
			return false
		}
	}
	return tasks
}

// TrialDone reports whether the original trial assignment has an accepted result.
// A reply to the owner stays submitted. It can close a trial only after the team
// finished and accepted work delegated on this request. Core checks each planned
// stage and the check run against the tree recorded at this transition.
func (s State) TrialDone() bool {
	if !s.Trial.Active() {
		return false
	}
	for _, root := range s.Items {
		if root.ParentID != "" || root.ReviewOf != "" || root.FixOf != "" || root.SourceMessageID == "" || root.kind() != ItemKindTask {
			continue
		}
		if root.State != ItemSubmitted {
			return root.State == ItemDone
		}
		report := s.lastResult(root.ID)
		if !isHumanRoot(root) || report == nil || report.ServiceAction != "" || strings.TrimSpace(report.Text) == "" || !s.TeamFinished() {
			return false
		}
		return slices.ContainsFunc(s.Items, func(part Item) bool {
			return part.SourceMessageID == root.SourceMessageID && part.ParentID != "" && part.ReviewOf == "" && part.FixOf == "" &&
				part.kind() == ItemKindTask && part.State == ItemDone
		})
	}
	return false
}
