package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func (uc *RoleToolCalls) reportProgress(ctx context.Context, store workstate.SkillStore, binding workskillv1.Binding, call workskillv1.ToolCall) (workskillv1.ToolResponse, error) {
	out := workskillv1.ToolResponse{Status: workskillv1.StatusRefused, Effect: workskillv1.EffectNone}
	phase, text := call.Arguments["phase"], strings.TrimSpace(call.Arguments["text"])
	if len(call.Arguments) != 2 || !validProgressPhase(phase) || text == "" ||
		len(text) > work.MaxOwnerProgressBytes || !storable(text) || strings.ContainsAny(text, "\r\n") {
		return refuseTool(out, workskillv1.CodeToolArguments, "give a phase and one short line for the owner"), nil
	}
	if !uc.ownerAudience(ctx, binding.Ref.WorkID, true) {
		return refuseTool(out, workskillv1.CodeToolRefused, "progress is available in the owner's private Work"), nil
	}

	// Each attempt has one receipt per phase. Starting an assignment is
	// published once across its attempts.
	requestID := "progress:" + phase
	fingerprint, err := skillFingerprint(binding, requestID, workskillv1.OperationTool, mustJSON(call.Arguments))
	if err != nil {
		return out, err
	}
	_, _, raw, err := store.ApplySkillCall(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID, requestID, fingerprint,
		func(state work.State, session workstate.SkillSession) (work.State, []work.Event, []work.Outgoing, workstate.SkillSession, json.RawMessage, error) {
			meta, err := decodeSkillMetadata(session.Data)
			if err != nil {
				return state, nil, nil, session, nil, err
			}
			receipt := workskillv1.Response{RequestID: requestID, ReceiptID: newReceiptID(), Status: workskillv1.StatusApplied, Effect: workskillv1.EffectCommitted}
			if meta.Binding != binding || !meta.Native || meta.Closed {
				return skillReply(state, session, meta, responseRefusal(receipt, "native_binding_mismatch", "the attempt binding is not active", "", "", nil), nil, nil)
			}
			attempt, _, err := validateNativeAttempt(state, binding, false)
			if err != nil {
				return refusalSkillTransition(state, session, meta, receipt, err, workskillv1.OperationTool, "", "")
			}
			if phase == "start" && hasProgressTeam(state.Work.Participants) {
				refusal := responseRefusal(receipt, workskillv1.CodeToolRefused, "For a team, tell the owner what you understood in understanding on the first delegate action.", "phase", attempt.ItemID, nil)
				return skillReply(state, session, meta, refusal, nil, nil)
			}
			messageID, published := ownerProgressMessageID(state, attempt, phase)
			receipt.Data = mustJSON(struct {
				MessageID string `json:"message_id"`
			}{messageID})
			if published {
				receipt.Effect = workskillv1.EffectNone
				return skillReply(state, session, meta, receipt, nil, nil)
			}
			next, events, err := state.ReportOwnerProgress("progress:"+messageID, reportOrigin, attempt.ExecutionRequestID, messageID, text)
			if err != nil {
				return refusalSkillTransition(state, session, meta, receipt, err, workskillv1.OperationTool, "", "")
			}
			return skillReply(state, session, meta, receipt, events, nil, next)
		})
	if errors.Is(err, workstate.ErrSkillCallLimit) {
		return refuseTool(out, "call_budget", "the attempt exhausted its call allowance"), nil
	}
	if err != nil {
		return out, err
	}
	var receipt workskillv1.Response
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return out, err
	}
	return workskillv1.ToolResponse{Status: receipt.Status, Effect: receipt.Effect, Code: receipt.Code, Message: receipt.Message, Data: receipt.Data}, nil
}

// hasProgressTeam reports whether the Work has more than one participant outside its service roles.
func hasProgressTeam(participants []work.Participant) bool {
	members := 0
	for _, participant := range participants {
		if !participant.Kind.Service() {
			members++
		}
	}
	return members > 1
}

func ownerProgressMessageID(state work.State, attempt work.Attempt, phase string) (string, bool) {
	if phase != "start" {
		return workids.Derived(work.OwnerProgressIDPrefix, attempt.ExecutionRequestID+":"+phase), false
	}
	messageID := workids.Derived(work.OwnerProgressIDPrefix, attempt.ItemID+":start")
	alreadyStarted := map[string]bool{messageID: true}
	for _, earlier := range state.Attempts {
		if earlier.ItemID == attempt.ItemID {
			// Earlier versions used the attempt as the start's identity.
			alreadyStarted[workids.Derived(work.OwnerProgressIDPrefix, earlier.ExecutionRequestID+":start")] = true
		}
	}
	for _, message := range state.PeerMessages {
		if message.ItemID == attempt.ItemID && alreadyStarted[message.ID] {
			return message.ID, true
		}
	}
	return messageID, false
}

func validProgressPhase(phase string) bool {
	return phase == "start" || phase == "update" || phase == "blocked"
}
