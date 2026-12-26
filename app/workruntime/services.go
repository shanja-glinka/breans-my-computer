package workruntime

import (
	"context"
	"encoding/json"
	"slices"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/servicev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const serviceToolName = "service"

// ServiceReader reads a connected service through the signed private Work bridge.
type ServiceReader interface {
	ReadService(context.Context, workbridgev1.ServiceReadBody) (servicev1.Response, error)
}

// WithServices installs the computer's read-only service bridge.
func (uc *RoleToolCalls) WithServices(reader ServiceReader) *RoleToolCalls {
	uc.services = reader
	return uc
}

// serviceRead uses the local gate receipt as the call identifier. The model cannot choose a key or supply authority.
func (uc *RoleToolCalls) serviceRead(ctx context.Context, state work.State, binding workskillv1.Binding, at attemptRole, call workskillv1.ToolCall, gateID string) (workskillv1.ToolResponse, error) {
	var out workskillv1.ToolResponse
	switch call.Arguments["op"] {
	case servicev1.OpList, servicev1.OpTool, servicev1.OpRead:
	default:
		return serviceChangeRefusal(), nil
	}
	args, valid := serviceSelection(call.Arguments)
	if !valid {
		return refuseTool(out, workskillv1.CodeToolArguments, "Use list, tool or read with the fields of that operation. Pass arguments as a JSON object encoded as text."), nil
	}
	reader, ok := uc.store.(workstate.SkillSessionReader)
	if !ok || uc.services == nil {
		return refuseTool(out, workskillv1.CodeToolUnavailable, "This computer cannot reach connected services."), nil
	}
	source, ok := ownerAssignmentSource(state, at.ItemID)
	if !ok || binding.Ref.Lead || !serviceParticipant(state, at.ParticipantID) {
		return refuseTool(out, workskillv1.CodeToolRefused, "Only a participant on the owner's private assignment may read a connected service."), nil
	}
	body := workbridgev1.ServiceReadBody{
		WorkID: state.Work.ID, ConfigRevision: state.Work.ConfigRevision,
		Key: binding.Ref.ExecutionRequestID + ":" + gateID, Args: args,
	}
	if !body.Valid() {
		return refuseTool(out, workskillv1.CodeToolArguments, "The service selection or Work binding is invalid."), nil
	}
	answer, err := uc.services.ReadService(ctx, body)
	if err != nil || answer.Working || ctx.Err() != nil {
		return refuseTool(out, workskillv1.CodeToolUnavailable, "The service read was not confirmed for this private Work."), nil
	}
	now, session, err := reader.ReadSkillSession(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID)
	if err != nil {
		return out, err
	}
	meta, err := decodeSkillMetadata(session.Data)
	if err != nil {
		return out, err
	}
	attempt, _, validationErr := validateNativeAttempt(now, binding, false)
	if meta.Binding != binding || !meta.Native || meta.Closed || validationErr != nil || now.Work.ConfigRevision != body.ConfigRevision ||
		attempt.ItemID != at.ItemID || attempt.ParticipantID != at.ParticipantID || !serviceParticipant(now, attempt.ParticipantID) ||
		!meta.matchesProject(now, attempt.ItemID) || now.ProjectNoticeAttempt(attempt.ExecutionRequestID) {
		return refuseTool(out, workskillv1.CodeToolRefused, "The Work attempt ended or changed during the service read."), nil
	}
	current, ok := ownerAssignmentSource(now, attempt.ItemID)
	if !ok || current.ID != source.ID || current.Text != source.Text || current.AuthorID != source.AuthorID {
		return refuseTool(out, workskillv1.CodeToolRefused, "The owner's assignment changed during the service read."), nil
	}
	out = serviceAnswer(answer, args.Op)
	if out.Status == workskillv1.StatusApplied {
		if err := uc.tools.RecordToolCall(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID, at.Role,
			serviceToolName, serviceToolName, toolOutcomeOK, uc.clock.Now().UnixMilli()); err != nil {
			return workskillv1.ToolResponse{}, err
		}
	}
	return out, nil
}

func serviceParticipant(state work.State, id string) bool {
	return id != "" && id != state.Work.RepresentativeID && id != state.Cooperator()
}

func serviceSelection(values map[string]string) (servicev1.Args, bool) {
	var args servicev1.Args
	for name, value := range values {
		switch name {
		case "op":
			args.Op = value
		case "service":
			args.Service = value
		case "tool":
			args.Tool = value
		case "words":
			args.Words = value
		case "arguments":
			args.Arguments = json.RawMessage(value)
		default:
			return servicev1.Args{}, false
		}
	}
	return args, args.Validate() == nil
}

func serviceChangeRefusal() workskillv1.ToolResponse {
	return refuseTool(workskillv1.ToolResponse{}, servicev1.ChangeInChat, "Work can only read services. Tell the owner to request changes from their assistant in private chat.")
}

// serviceAnswer exposes only the selected operation's data. Discovery never advertises a write.
func serviceAnswer(answer servicev1.Response, op string) workskillv1.ToolResponse {
	var out workskillv1.ToolResponse
	switch answer.Code {
	case servicev1.PressRequired:
		return refuseTool(out, servicev1.PressRequired, "This read needs the owner's approval. Ask them to request it from their assistant in private chat.")
	case servicev1.ChangeInChat, servicev1.UseChange:
		return serviceChangeRefusal()
	case "":
	default:
		return refuseTool(out, workskillv1.CodeToolUnavailable, "The service could not answer. Check the connection and the action in private chat.")
	}
	text := answer.Text
	if op != servicev1.OpRead {
		if op == servicev1.OpList {
			answer.Services = slices.DeleteFunc(slices.Clone(answer.Services), func(item servicev1.Listed) bool { return item.Changes })
			answer.Tool = nil
		} else {
			if answer.Tool == nil {
				return refuseTool(out, workskillv1.CodeToolUnavailable, "The service did not return an action.")
			}
			if answer.Tool.Changes {
				return serviceChangeRefusal()
			}
			answer.Services = nil
		}
		answer.Text = ""
		for {
			answer.Total = len(answer.Services)
			data, err := json.Marshal(answer)
			if err != nil {
				return refuseTool(out, workskillv1.CodeToolUnavailable, "The service returned invalid action data.")
			}
			if len(data) <= servicev1.MaxText {
				text = string(data)
				break
			}
			if len(answer.Services) < 2 {
				return refuseTool(out, workskillv1.CodeToolUnavailable, "The service action description is too large.")
			}
			answer.Services = answer.Services[:len(answer.Services)-1]
			answer.Cut = true
		}
	}
	if len(text) > servicev1.MaxText {
		end := servicev1.MaxText
		for !utf8.RuneStart(text[end]) {
			end--
		}
		text, answer.Cut = text[:end], true
	}
	out.Status, out.Effect = workskillv1.StatusApplied, workskillv1.EffectNone
	out.Data = workskillv1.ToolOutcome{Output: text, Truncated: answer.Cut}.Encode()
	return out
}
