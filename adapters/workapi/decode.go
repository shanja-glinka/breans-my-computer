package workapi

import (
	"encoding/json"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// toWork converts a configuration to the value of package work under the id it is registered with.
func toWork(c workv1.WorkConfig, id string) work.Work {
	parts := make([]work.Participant, 0, len(c.Participants))
	for _, p := range c.Participants {
		parts = append(parts, work.Participant{ID: p.ID, AgentID: p.AgentID, Roles: p.Roles, DefaultRole: p.DefaultRole})
	}
	var roles []work.RoleSpec
	for _, r := range c.LocalRoles {
		roles = append(roles, work.RoleSpec{Key: r.Key, ReviewBy: r.ReviewBy})
	}
	return work.Work{
		ID:                id,
		OwnerID:           c.OwnerID,
		Participants:      parts,
		RepresentativeID:  c.RepresentativeID,
		ConfigRevision:    c.ConfigRevision,
		LocalOnly:         c.LocalOnly || c.LocalCooperatorID != "",
		LocalCooperatorID: c.LocalCooperatorID,
		Roles:             roles,
		Limits:            work.Limits{MaxParallelPerParticipant: c.Limits.MaxParallelPerParticipant, MaxAttempts: c.Limits.MaxAttempts, MaxReviewRounds: c.Limits.MaxReviewRounds},
	}
}

// configOf converts a work of package work to its configuration view.
func configOf(w work.Work) workv1.WorkConfig {
	parts := make([]workv1.Participant, 0, len(w.Participants))
	for _, p := range w.Participants {
		parts = append(parts, workv1.Participant{ID: p.ID, AgentID: p.AgentID, Roles: p.Roles, DefaultRole: p.DefaultRole})
	}
	var roles []workv1.LocalRole
	limits := workv1.Limits{MaxParallelPerParticipant: w.Limits.MaxParallelPerParticipant, MaxAttempts: w.Limits.MaxAttempts}
	if w.LocalOnly {
		for _, r := range w.Roles {
			roles = append(roles, workv1.LocalRole{Key: r.Key, ReviewBy: r.ReviewBy})
		}
		limits.MaxReviewRounds = w.Limits.MaxReviewRounds
	}
	return workv1.WorkConfig{
		ID:                w.ID,
		OwnerID:           w.OwnerID,
		Participants:      parts,
		RepresentativeID:  w.RepresentativeID,
		ConfigRevision:    w.ConfigRevision,
		LocalOnly:         w.LocalOnly,
		LocalCooperatorID: w.LocalCooperatorID,
		LocalRoles:        roles,
		Limits:            limits,
	}
}

// checkConfig refuses a configuration with an id field that does not fit checkID. The id fields are the work,
// owner, representative, configuration revision, and the participant and agent ids.
func checkConfig(c workv1.WorkConfig) error {
	if err := checkIDs(c.ID, c.OwnerID, c.RepresentativeID, c.ConfigRevision, c.LocalCooperatorID); err != nil {
		return err
	}
	if (len(c.LocalRoles) != 0 || c.Limits.MaxReviewRounds != 0) && !c.LocalOnly && c.LocalCooperatorID == "" {
		return fmt.Errorf("%w: local review rules require a local Work", errInvalidPayload)
	}
	if len(c.LocalRoles) > workbridgev1.MaxParticipants*workbridgev1.MaxRolesPerParticipant {
		return fmt.Errorf("%w: too many local roles", errInvalidPayload)
	}
	for _, r := range c.LocalRoles {
		if err := checkText(r.Key, work.MaxRoleKeyBytes); err != nil {
			return err
		}
		if err := checkText(r.ReviewBy, work.MaxRoleKeyBytes); err != nil {
			return err
		}
	}
	for _, p := range c.Participants {
		if err := checkIDs(p.ID, p.AgentID); err != nil {
			return err
		}
	}
	return nil
}

// commandPayload is the JSON object of every command. Each command reads the fields it names, and the
// decoder refuses any other field, so a misspelt field is an error and not an empty value.
type commandPayload struct {
	ItemID             string   `json:"item_id,omitempty"`
	MessageID          string   `json:"message_id,omitempty"`
	Text               string   `json:"text,omitempty"`
	AddressedTo        string   `json:"addressed_to,omitempty"`
	ReplyToQuestionID  string   `json:"reply_to_question_id,omitempty"`
	AssigneeID         string   `json:"assignee_id,omitempty"`
	ExpectedRevision   int64    `json:"expected_revision,omitempty"`
	ExecutionRequestID string   `json:"execution_request_id,omitempty"`
	QuestionID         string   `json:"question_id,omitempty"`
	AnswerMessageID    string   `json:"answer_message_id,omitempty"`
	ChildItemID        string   `json:"child_item_id,omitempty"`
	TargetID           string   `json:"target_id,omitempty"`
	Goal               string   `json:"goal,omitempty"`
	RecipientID        string   `json:"recipient_id,omitempty"`
	Finding            string   `json:"finding,omitempty"`
	Evidence           []string `json:"evidence,omitempty"`
	Reason             string   `json:"reason,omitempty"`
	// Role selects the work role of the item a command creates or assigns, among the roles of its participant.
	Role string `json:"role,omitempty"`
}

// commandInput decodes the payload of a command op and returns the input value of package work for it, with
// the decoded payload, which the answer uses to name the touched items. Every id field of the payload must fit
// checkID and the reason must fit checkReason; the actor fields are filled by the command use case from the
// request actor. An op that is not a command is errUnknownOp.
func commandInput(op string, raw json.RawMessage) (any, commandPayload, error) {
	var p commandPayload
	if err := decodeStrict(raw, &p); err != nil {
		return nil, p, err
	}
	if err := checkIDs(p.ItemID, p.MessageID, p.AddressedTo, p.ReplyToQuestionID, p.AssigneeID, p.ExecutionRequestID,
		p.QuestionID, p.AnswerMessageID, p.ChildItemID, p.TargetID, p.RecipientID, p.Finding); err != nil {
		return nil, p, err
	}
	if err := checkReason(p.Reason); err != nil {
		return nil, p, err
	}
	if err := checkText(p.Role, work.MaxRoleKeyBytes); err != nil {
		return nil, p, err
	}
	for _, body := range append([]string{p.Text, p.Goal}, p.Evidence...) {
		if err := checkBody(body); err != nil {
			return nil, p, err
		}
	}
	in, err := commandOp(op, p)
	return in, p, err
}

// commandOp returns the input value of package work for a command op and its decoded payload.
func commandOp(op string, p commandPayload) (any, error) {
	switch op {
	case workv1.OpAcceptMessage:
		return work.AcceptMessageInput{ItemID: p.ItemID, MessageID: p.MessageID, Text: p.Text, AddressedTo: p.AddressedTo, ReplyToQuestionID: p.ReplyToQuestionID, Role: p.Role}, nil
	case workv1.OpAssign:
		return work.AssignInput{ItemID: p.ItemID, AssigneeID: p.AssigneeID, ExpectedRevision: p.ExpectedRevision, Role: p.Role}, nil
	case workv1.OpAsk:
		return work.AskInput{ExecutionRequestID: p.ExecutionRequestID, QuestionID: p.QuestionID, Text: p.Text, AddressedTo: p.AddressedTo}, nil
	case workv1.OpAnswer:
		return work.AnswerInput{QuestionID: p.QuestionID, AnswerMessageID: p.AnswerMessageID, Text: p.Text}, nil
	case workv1.OpDelegate:
		return work.DelegateInput{ExecutionRequestID: p.ExecutionRequestID, ChildItemID: p.ChildItemID, TargetID: p.TargetID, Goal: p.Goal, Role: p.Role}, nil
	case workv1.OpProposeHandover:
		return work.ProposeHandoverInput{ItemID: p.ItemID, RecipientID: p.RecipientID}, nil
	case workv1.OpAcceptHandover:
		return work.AcceptHandoverInput{ItemID: p.ItemID}, nil
	case workv1.OpAcceptResult:
		return work.AcceptResultInput{ItemID: p.ItemID}, nil
	case workv1.OpStop:
		return work.StopInput{ItemID: p.ItemID}, nil
	case workv1.OpConfirmStopped:
		return work.ConfirmStoppedInput{ExecutionRequestID: p.ExecutionRequestID}, nil
	case workv1.OpClarify:
		return work.ClarifyInput{MessageID: p.MessageID, ReplyToQuestionID: p.ReplyToQuestionID, AddressedTo: p.AddressedTo, ItemID: p.ItemID, Role: p.Role}, nil
	case workv1.OpCondition:
		return work.RecordConditionInput{RootItemID: p.ItemID, MessageID: p.MessageID, Interpretation: p.Text}, nil
	case workv1.OpReconcile:
		return work.ReconcileInput{ItemID: p.ItemID, ExecutionRequestID: p.ExecutionRequestID, Finding: work.ReconcileFinding(p.Finding), Text: p.Text, Evidence: p.Evidence, Reason: p.Reason}, nil
	}
	return nil, errUnknownOp
}
