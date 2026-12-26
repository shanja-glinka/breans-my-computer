package projectjobs

import (
	"cmp"
	"path"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// defaultPageWidth is the window of a look that named none, in CSS pixels.
const defaultPageWidth = 1280

// RunsOf returns up to limit recent results, newest first, keeping the latest of each kind, name, directory and window width
// per item. A run on another assignment must not replace the only observation on the one being judged.
// It omits unfinished and cancelled jobs, local paths and program output.
func (s *Service) RunsOf(workID string, limit int) ([]work.RunFact, error) {
	jobs, err := s.Store.List()
	if err != nil {
		return nil, err
	}
	type subject struct {
		kind                Kind
		itemID, script, dir string
		width               int
	}
	out := []work.RunFact{}
	seen := map[subject]bool{}
	slices.SortStableFunc(jobs, func(a, b Job) int { return b.State.EndedAt.Compare(a.State.EndedAt) })
	for _, job := range jobs {
		r, st := job.Request, job.State
		if len(out) >= limit || r.Work != workID || r.Kind == KindPrepare || st.Status != StatusDone && st.Status != StatusFailed {
			continue
		}
		key := subject{kind: r.Kind, itemID: r.ItemID, script: r.Script, dir: path.Clean(r.Dir)}
		if r.Page != nil {
			key.width = cmp.Or(r.Page.Width, defaultPageWidth)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		fact := runFact(r, st)
		if st.Page != nil {
			fact.Page = &work.RunPage{Title: st.Page.Title, Text: st.Page.Text, Width: key.width, ConsoleErrors: len(st.Page.Console)}
			for _, step := range st.Page.Steps {
				if !step.OK {
					fact.Page.FailedSteps++
				}
			}
		}
		out = append(out, fact)
	}
	return out, nil
}

// ReviewRuns keeps both sides of a correction for the verdict, even when a newer run of the same script exists.
// A failed start or an interrupted worker cannot attest to a passing check with a default exit code of zero.
func (s *Service) ReviewRuns(workID string) ([]work.RunFact, error) {
	jobs, err := s.Store.List()
	if err != nil {
		return nil, err
	}
	var out []work.RunFact
	for _, job := range jobs {
		r, st := job.Request, job.State
		if r.Work != workID || r.Kind != KindRun && r.Kind != KindCheck || st.Status != StatusDone || st.Reason != "" {
			continue
		}
		out = append(out, runFact(r, st))
	}
	return out, nil
}

func runFact(r Request, st State) work.RunFact {
	return work.RunFact{
		Kind: string(r.Kind), Name: r.Script, Dir: path.Clean(r.Dir), AttemptID: r.ExecutionID, ParticipantID: r.Participant, ItemID: r.ItemID,
		Tree: st.Tree, Reason: st.Reason, ExitCode: st.ExitCode, TimedOut: st.TimedOut, ByChecker: !r.Write, AtMs: st.EndedAt.UnixMilli(),
	}
}
