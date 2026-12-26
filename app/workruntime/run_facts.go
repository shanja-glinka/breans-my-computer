package workruntime

import (
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// maxRunFacts bounds the runs a turn is told about; the layer of the turn shows as many of them as fit it.
const maxRunFacts = 24

// ProjectRuns tells what the computer ran for a work, the newest first ([projectjobs.Service.RunsOf]).
type ProjectRuns interface {
	RunsOf(workID string, limit int) ([]work.RunFact, error)
}

// ProjectJournal supplies the short list for turns and the check history for an independent review.
type ProjectJournal interface {
	ProjectRuns
	ReviewRuns(workID string) ([]work.RunFact, error)
}

// runFacts reads the runs for a turn. They are never a condition of the turn: a journal that cannot be read is no list at all, which is not
// the same as an empty one.
func runFacts(runs ProjectRuns, workID string) []work.RunFact {
	if runs == nil {
		return nil
	}
	facts, err := runs.RunsOf(workID, maxRunFacts)
	if err != nil {
		return nil
	}
	return facts
}

// WithRuns gives the turns the schedule starts what the computer ran for their work. It returns uc.
func (uc *Schedule) WithRuns(runs ProjectRuns) *Schedule {
	uc.runs = runs
	return uc
}

// WithRuns gives the turns of the local lane what the computer ran for their work. It returns uc.
func (uc *AssistantDispatch) WithRuns(runs ProjectRuns) *AssistantDispatch {
	uc.runs = runs
	return uc
}

// AttemptPicture returns the picture of the page an attempt looked at last, reduced as the one of a result is; false when it looked at none
// or the picture cannot be read.
func AttemptPicture(shots PageShots, workID, executionRequestID string) ([]byte, bool) {
	if shots == nil || workID == "" || executionRequestID == "" {
		return nil, false
	}
	path, _, ok := shots.LatestShot(workID, executionRequestID, "", "")
	if !ok {
		return nil, false
	}
	picture, err := reducedPicture(path)
	return picture, err == nil
}
