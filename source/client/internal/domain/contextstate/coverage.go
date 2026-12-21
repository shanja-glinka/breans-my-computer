package contextstate

// CoversCursor reports whether r retains the prior trigger and completed-round
// boundary in the same memory scope. A new human trigger resets the round cursor;
// rounds within one trigger may only stay equal or advance in the same cycle.
// Source completeness and live access are separately checked by the repository.
func (r Revision) CoversCursor(prior Revision) bool {
	if r.Scope != prior.Scope || r.CutoffAt.Before(prior.CutoffAt) {
		return false
	}
	if r.CutoffID == prior.CutoffID {
		return r.CycleID == prior.CycleID && r.MaxRound >= prior.MaxRound
	}
	if r.CutoffAt.Equal(prior.CutoffAt) {
		if r.CutoffID < prior.CutoffID {
			return false
		}
	}
	return true
}
