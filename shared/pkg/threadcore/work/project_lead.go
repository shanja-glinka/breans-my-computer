package work

import (
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// maxLeadReasonBytes bounds why the representative turned project tracking on.
const maxLeadReasonBytes = 1000

// leadProjectHint is shown with a message of the owner the representative may turn into a project (D-224 item 8).
const leadProjectHint = "If in this message the owner asks to bring the work to a result without further instructions, or to keep going on your own, take the action " +
	"lead_project before anything else: text is why you read the request so, projectMode is finite (until the result) or continuous (until the owner stops it). " +
	"The request then becomes the project of this work, and your next turn hands it to the cooperator. Say so to the owner in plain words: you lead it from here and " +
	"report the result. The words of the owner give this right. A request with one result is an ordinary task, also when the owner leaves the choices to you " +
	"(\"decide yourselves\"): do not take the action for it. Take continuous only when the owner asks for work that goes on after the first result."

// teamAssembledHint keeps the words "assemble a team and do it" from becoming a task or a condition of the team that was assembled for them.
const teamAssembledHint = "These participants are the team of this work, already assembled. Words of the person about assembling, finding or making a team are fulfilled " +
	"by it: do not hand them out, do not make them a condition and do not check them. What is left is the result the person asked for."

// personSeesHint tells the representative what reaches the person: news about a result is not the result.
const personSeesHint = "The person reads only your messages and the files attached to them: not the board, not the project folder, not what participants handed in. " +
	"When the work is finished, your answer holds the result itself: texts the person asked for in full, longer ones and everything else as attached files. " +
	"Leave out ids, the course of reviews and how the board works; say what was not done or not checked in plain words."

// LeadProjectInput is the representative's decision to lead the request of the owner as a project (D-224 item 8).
type LeadProjectInput struct {
	CommandRef, ExecutionRequestID string
	Reason                         string
	Continuous                     bool
	Origin                         threadcore.Origin
}

// leadable reports whether the item at position ii is a request the representative may lead as a project by its own decision: a message the owner
// wrote to it, under the conditions the command of the owner has (projectInput), in a work without a project, with nothing handed out yet.
func (s State) leadable(ii int) bool {
	it := s.Items[ii]
	if s.Project != nil || s.Stopped() || !s.Work.Coop || s.Work.LocalOnly || s.cooperator() != CooperatorID || s.Work.RepresentativeID == "" ||
		!isHumanRoot(it) || it.ReportOf != "" || it.AuthorID != s.Work.OwnerID || it.AssigneeID != s.Work.RepresentativeID {
		return false
	}
	mi := s.messageIndex(it.SourceMessageID)
	if mi < 0 {
		return false
	}
	m := s.Messages[mi]
	if m.AuthorID != s.Work.OwnerID || m.ItemID != it.ID || m.Reply != nil || m.ReplyToQuestionID != "" ||
		(m.AddressedTo != "" && m.AddressedTo != s.Work.RepresentativeID) {
		return false
	}
	if _, lines := projectLines(m.Text); len(lines) == 0 {
		return false
	}
	return !slices.ContainsFunc(s.Items, func(x Item) bool { return x.ParentID == it.ID || x.ReviewOf == it.ID })
}

// LeadProject makes the owner's request the project of the work at the decision of the representative. The words of the owner stay the source of the
// project; the reason of the representative is kept beside them. The turn ends, and the next one takes the request in as after the owner's command.
func (s State) LeadProject(cmd LeadProjectInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.Reason == "" || len(cmd.Reason) > maxLeadReasonBytes {
		return s, nil, nil, fmt.Errorf("%w: say in up to %d bytes why the owner's words ask for a project", ErrInvalid, maxLeadReasonBytes)
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	if s.Attempts[ai].ParticipantID != s.Work.RepresentativeID {
		return s, nil, nil, fmt.Errorf("%w: only the representative leads the project", ErrForbidden)
	}
	if s.Project != nil {
		return s, nil, nil, fmt.Errorf("%w: the work has a project already", ErrInvalidTransition)
	}
	ii := s.itemIndex(s.Attempts[ai].ItemID)
	if ii < 0 || !s.leadable(ii) {
		return s, nil, nil, fmt.Errorf("%w: a project starts from a message of the owner that nothing was handed out for", ErrForbidden)
	}
	next, evs, out, err := s.Continue(ContinueInput{CommandRef: cmd.CommandRef, Origin: cmd.Origin, ExecutionRequestID: cmd.ExecutionRequestID})
	if err != nil {
		return s, nil, nil, err
	}
	item := &next.Items[ii]
	goal, lines := projectLines(next.Messages[next.messageIndex(item.SourceMessageID)].Text)
	next.Project = &Project{Source: item.SourceMessageID, Version: 1, Continuous: cmd.Continuous}
	next.Project.attachBatch(item, evs[0].Seq, goal, lines, true)
	for i := range next.Project.Directions {
		next.Project.Directions[i].Reason = "Ведущий ведёт проект по просьбе владельца: " + cmd.Reason
	}
	return next, evs, out, nil
}
