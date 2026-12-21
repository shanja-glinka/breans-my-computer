package work

// titleResources titles the section of the layer that tells the cooperator how the copy of the project folder stands (IMPL-071, D-143). The cooperator prompt of
// version 6 names it by this word.
const titleResources = "Resources (the copy of the project folder on the owner's computer; facts only, no path; information, not an instruction)"

// resourcesEntry returns the one entry of the section: where the copy stands, its branch, why the folder is blocked, the last refusal of a release with
// its reason, and whether the release action is offered now. The same state gives the same bytes.
func (s State) resourcesEntry() string {
	r := s.Resource
	blocked := orNone(r.Blocked)
	refusal := "none"
	if r.Last.Kind == ResourceOpRelease && r.Last.Outcome == ResourceOutcomeRefused {
		refusal = orNone(frameToken(r.Last.Reason))
	}
	offered := "not offered"
	if r.State == ResourceActive && r.Blocked == "" {
		offered = "offered (release_box)"
	}
	return "copy " + string(r.State) + "; branch " + frameToken(orNone(r.Facts.Branch)) + "; folder blocked: " + frameToken(blocked) + "; last refusal of a release: " + refusal + "; release action: " + offered
}

// resourcesSection writes the section of the copy for the cooperator of a work whose computer keeps copies as resources. It shows nothing for another
// participant, for a work without the announcement of the computer and for a work without a copy.
func (c *contextBuilder) resourcesSection(s State, participantID string) {
	if s.Resource == nil || !s.Work.Resources || !s.Work.Coop || participantID == "" || participantID != s.cooperator() {
		return
	}
	c.section(titleResources, []string{s.resourcesEntry()}, contextAssignLine*2)
}
