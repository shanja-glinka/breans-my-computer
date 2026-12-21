package work

import (
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// ProjectProviderHold is scoped to the participant of a trusted terminal
// report. The execution protocol does not identify a shared login. Never
// infer one from a model name or move that participant to another login.
type ProjectProviderHold struct {
	ParticipantID string
	UntilMs       int64
}

// EventProjectCapacityReleased records expiry or an owner's explicit release of project provider holds.
const EventProjectCapacityReleased EventKind = "project_capacity_released"

func (p *Project) deferParticipant(id string, until int64) {
	for i, h := range p.ProviderHolds {
		if h.ParticipantID == id {
			p.ProviderHolds[i].UntilMs = max(h.UntilMs, until)
			return
		}
	}
	p.ProviderHolds = append(p.ProviderHolds, ProjectProviderHold{ParticipantID: id, UntilMs: until})
}

func (p *Project) validateCapacity() error {
	seen := make(map[string]bool)
	for _, h := range p.ProviderHolds {
		if h.ParticipantID == "" || seen[h.ParticipantID] || h.UntilMs <= 0 {
			return fmt.Errorf("%w: invalid project provider hold", ErrInvalid)
		}
		seen[h.ParticipantID] = true
	}
	return nil
}

func (p *Project) limited(id string, now int64) bool {
	return p != nil && slices.ContainsFunc(p.ProviderHolds, func(h ProjectProviderHold) bool {
		return h.ParticipantID == id && h.UntilMs > now
	})
}

func (s State) unavailableHolders(it Item, now int64) []string {
	excluded := s.projectExcludedAuthors(it)
	if p := s.Project; p != nil {
		if failed := p.failedHolders(it.ParentID); failed != nil {
			excluded = append(excluded, (*failed)...)
		}
		for _, h := range p.ProviderHolds {
			if h.UntilMs > now {
				excluded = append(excluded, h.ParticipantID)
			}
		}
	}
	return excluded
}

func (p *Project) failedHolders(parent string) *[]string {
	if j := p.group(parent); j >= 0 {
		return &p.Groups[j].Unavailable
	}
	if j := p.page(parent); j >= 0 {
		return &p.Pages[j].Unavailable
	}
	return nil
}

func (p *Project) clearFailedHolders() {
	for i := range p.Pages {
		p.Pages[i].Unavailable = nil
	}
	for i := range p.Groups {
		p.Groups[i].Unavailable = nil
	}
}

// Only a terminal failure from the system naming a definite failure to
// dispatch may return an automatically posted task to the same role. A
// model's text, a timeout and an unknown effect cannot authorize a handoff.
func (s State) projectHolderLost(item Item, cmd FailAttemptInput) bool {
	if s.Project == nil || cmd.Outcome != OutcomeFailed || cmd.Origin != threadcore.OriginSystem ||
		cmd.Reason != "worker_unavailable" || !item.internalPart() || item.AuthorID != CooperatorID ||
		item.AddressedTo != "" || item.Role == "" {
		return false
	}
	failed := s.Project.failedHolders(item.ParentID)
	if failed == nil {
		return false
	}
	if !slices.Contains(*failed, item.AssigneeID) {
		*failed = append(*failed, item.AssigneeID)
	}
	return true
}

// Temporary limits may expire. A definitively unavailable holder is
// excluded for this block, including its replans, until an owner resumes
// or reconfigures the team. A busy alternate can take the queued task later.
func (s State) projectHasAlternative(item Item) bool {
	failed := s.Project.failedHolders(item.ParentID)
	if failed == nil || len(*failed) == 0 {
		return true
	}
	authors := s.projectExcludedAuthors(item)
	return slices.ContainsFunc(s.roleHolders(item.Role), func(id string) bool {
		return !slices.Contains(*failed, id) && !slices.Contains(authors, id)
	})
}
