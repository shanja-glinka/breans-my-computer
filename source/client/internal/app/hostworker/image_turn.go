package hostworker

import (
	"encoding/json"
	"strings"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// workToolImages reports whether a Work attempt can return an image to the model, from what the attempt can actually return: a role tool of
// the attempt that declares the PNG result (the work core said so when the binding was opened), offered through the tools of version 2 while
// the live core returns typed role-tool images; or a file of the Work read as an image, which the participant server serves only while the
// files of the Work are kept on this computer. Any other attempt, one of a role with text tools only included, is a text turn: it keeps the
// output limit and the session of a text turn.
func (w *Worker) workToolImages(a *attempt, env ports.Envelope) bool {
	if a.workFiles {
		return true
	}
	version, _ := workskillv1.IsCatalog(env.Payload.WorkSkillNames)
	return version == workskillv1.CatalogVersionV2 && a.workRoleImages && w.workCoreState().ImageOutput
}

// imageNotAdmitted is what a Work tool answer says instead of an image the turn does not admit.
const imageNotAdmitted = "The image is not shown: this turn takes no images."

// withoutUnadmittedImage drops the image of a Work tool answer of an attempt that was decided to be a text turn ([Worker.workToolImages]),
// whatever the core or the file store returned after that decision: such a turn has no image allowance and keeps its CLI session, so an image
// would end the turn at the output limit or stay in the session file (D-156 point 6).
func withoutUnadmittedImage(resp ports.WorkParticipantResponse, images bool) ports.WorkParticipantResponse {
	if images || resp.Image == nil {
		return resp
	}
	resp.Image = nil
	resp.Message = strings.TrimSpace(resp.Message + " " + imageNotAdmitted)
	return resp
}

// withoutImageData is the result of a turn that could see an image without image data in its answer: the raw text and the structured output go to
// Core in the receipt the host journals, and an answer that repeats a screenshot by accident must not carry it there (D-156 point 6). A JSON answer is
// cleaned in its decoded string values, so a JSON escape hides nothing and every other value (a long hash, an id, a long text) stays as it was; a
// raw text that is no JSON is cleaned as one text. An output that cannot be walked becomes null, as an answer that is not JSON does.
func withoutImageData(result ports.TurnResult) ports.TurnResult {
	if text := strings.TrimSpace(result.RawText); text != "" {
		if out, changed, err := orch.SanitizeImageJSON([]byte(text)); err == nil {
			if changed {
				result.RawText = string(out)
			}
		} else {
			result.RawText, _ = orch.SanitizeImageText(result.RawText)
		}
	}
	if len(result.Output) > 0 {
		out, changed, err := orch.SanitizeImageJSON(result.Output)
		switch {
		case err != nil:
			result.Output = json.RawMessage("null")
		case changed:
			result.Output = json.RawMessage(out)
		}
	}
	return result
}

// withoutImageArgs is a call of a Work skill of a turn that could see an image without image data in its arguments, before the work core stores
// them (a staged handoff, a message, a note): the decoded string values are cleaned as an answer's are (D-156 point 6). Arguments that are no JSON go
// as they are: the work core refuses them without storing them.
func withoutImageArgs(call ports.WorkParticipantCall, images bool) ports.WorkParticipantCall {
	if !images || len(call.Args) == 0 {
		return call
	}
	if out, changed, err := orch.SanitizeImageJSON(call.Args); err == nil && changed {
		call.Args = json.RawMessage(out)
	}
	return call
}
