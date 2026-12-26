package workruntime

import (
	"context"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// trialOf keeps the immutable origin of the trial separate from ordinary continuations.
func trialOf(f workbridgev1.ProjectFolder) work.TeamTrial {
	return work.TeamTrial{TrialOf: f.TrialOf, TrialDraft: f.TrialDraft, TrialSource: f.TrialSource, TrialAttempt: f.TrialAttempt}
}

func validTrial(t work.TeamTrial, workID string) bool {
	f := workbridgev1.ProjectFolder{TrialOf: t.TrialOf, TrialDraft: t.TrialDraft, TrialSource: t.TrialSource, TrialAttempt: t.TrialAttempt}
	return f.TrialOf != "" && f.TrialOf != workID && f.Valid()
}

func sameTrial(a, b work.TeamTrial) bool {
	a.AcceptedTree, b.AcceptedTree = "", ""
	return a == b
}

// trialCommand allows only fixed local Git operations and guarded project checks.
// ChangesState and the command author's identity cannot grant access outside the copy.
func trialCommand(exec ToolExecutor, tool workstate.StoredTool) bool {
	if tool.Tool.ImageOutputVersion != 0 {
		return false
	}
	switch tool.Tool.Command {
	case "git add -A", "git add -- {path}", "git -c core.hooksPath=/dev/null commit -m {message}",
		"git -c core.hooksPath=/dev/null commit -m {message} -- {path}", "git status --short --branch",
		"git diff", "git diff -- {path}", "git diff --staged":
		return true
	}
	if !runsProject(exec, tool.Tool) {
		return false
	}
	if !IsProjectCommand(tool.Tool.Command) {
		return tool.Tool.Command == "sh check.sh" || tool.Tool.Command == "npm run {script}"
	}
	switch strings.Fields(tool.Tool.Command)[2] {
	case "check", "run", "wait":
		return true
	}
	return false
}

// trialCopy verifies an existing copy without repairing or removing a locked worktree.
func (uc *ProjectFolders) trialCopy(ctx context.Context, repo string, plan BoxPlan) bool {
	disk, ok := uc.git.(workstate.BoxDisk)
	if !ok {
		return false
	}
	id, err := disk.Identify(ctx, plan.Path)
	if err != nil || !id.BackLinked || id.Head != "refs/heads/"+plan.Branch {
		return false
	}
	dev, ino, err := disk.RepoIdentity(ctx, repo)
	return err == nil && id.RepoDev == dev && id.RepoIno == ino
}

// trialFolder accepts only the recorded copy of this Work.
func trialFolder(s work.State, dir string) bool {
	place, ok := resultPlace(s)
	return ok && dir != "" && dir == place.Copy && s.Resource.AdmitsFolder()
}

// TrialDecisions reads an owner decision from the signed bridge for one attempt.
type TrialDecisions interface {
	TrialDecision(ctx context.Context, id string, ref workbridgev1.TrialRef) (string, error)
}

// WithTrialDecisions connects the result loop and owner commands to Core before either starts.
func (uc *WorkResults) WithTrialDecisions(reader TrialDecisions) *WorkResults {
	uc.boxes.trials = reader
	return uc
}

func (uc *BoxResources) trialDecision(ctx context.Context, st work.State) (string, error) {
	t := st.Trial
	if uc.trials == nil || !validTrial(t, st.Work.ID) {
		return "", nil
	}
	return uc.trials.TrialDecision(ctx, st.Work.ID, workbridgev1.TrialRef{
		Draft: t.TrialDraft, Source: t.TrialSource, Attempt: t.TrialAttempt,
	})
}

// TrialTrees reads the copy with the same identifier as the project job journal.
type TrialTrees interface {
	ResultTree(context.Context, string) string
}

type trialEvidence struct {
	seq  int64
	tree string
}

// trialTree fixes the copy before the write transaction, independently of any run or batch digest.
func trialTree(ctx context.Context, store workstate.Store, id string, reader TrialTrees) trialEvidence {
	if reader == nil {
		return trialEvidence{}
	}
	s, err := store.Load(ctx, id)
	if err != nil || !s.Trial.Active() || s.TrialDone() {
		return trialEvidence{}
	}
	place, ok := resultPlace(s)
	if !ok || place.Copy == "" || !s.Resource.AdmitsFolder() {
		return trialEvidence{}
	}
	return trialEvidence{seq: s.NextSeq, tree: reader.ResultTree(ctx, place.Copy)}
}

// accepted keeps the first acceptance independent of later turns and receipt replays.
func (e trialEvidence) accepted(prev, next work.State) work.State {
	if next.Trial.Active() && next.TrialDone() != prev.TrialDone() {
		next.Trial.AcceptedTree = ""
		if next.TrialDone() && prev.NextSeq == e.seq {
			next.Trial.AcceptedTree = e.tree
		}
	}
	return next
}

func (e trialEvidence) wrap(apply workstate.Transition) workstate.Transition {
	return func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		next, events, out, err := apply(s)
		return e.accepted(s, next), events, out, err
	}
}

// WithTrialTrees connects owner acceptance to the computer's project tree reader.
func (uc *Command) WithTrialTrees(t TrialTrees) *Command {
	uc.trees = t
	return uc
}
