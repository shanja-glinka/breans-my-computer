package projectjobs

import (
	"os"
	"slices"
	"time"
)

// LatestShot returns the picture of a page of the work for its owner, the page as it opened: of the last look that went well on a wide window, or on
// a phone when there was no other. It is false for a work without one.
func (s *Service) LatestShot(work string) (path string, at time.Time, ok bool) {
	jobs, err := s.Store.List()
	if err != nil {
		return "", time.Time{}, false
	}
	const phone = 600
	for _, job := range slices.Backward(jobs) {
		page := job.Request.Page
		if job.Request.Work != work || job.Request.Kind != KindLook || page == nil || job.State.Status != StatusDone || job.State.Reason != "" ||
			job.State.Page == nil || slices.ContainsFunc(job.State.Page.Steps, func(step StepSeen) bool { return !step.OK }) {
			continue
		}
		wide := page.Width == 0 || page.Width > phone
		if ok && !wide {
			continue
		}
		file := s.Store.Files(job.Request.ID).Cover
		if _, err := os.Stat(file); err != nil {
			continue
		}
		path, at, ok = file, job.State.EndedAt, true
		if wide {
			break
		}
	}
	return path, at, ok
}
