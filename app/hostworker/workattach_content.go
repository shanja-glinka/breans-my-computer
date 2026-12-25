package hostworker

import (
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

func (t *WorkTurnFiles) readWorkAV(ctx context.Context, env ports.Envelope, f workAttachment, r io.Reader, limit int64, resp ports.WorkParticipantResponse) ports.WorkParticipantResponse {
	preview := attachment.AVPreview{Status: attachment.StatusUnsupported, Reason: "the local audio/video decoder is unavailable on this computer"}
	if t.transfer.preview != nil {
		preview = t.transfer.preview.ReadAV(ctx, r, f.ContentType, f.Bytes, workImageBytes, limit)
	}
	return t.workFilePreview(ctx, env, f, preview, resp)
}

func (t *WorkTurnFiles) readWorkOffice(ctx context.Context, env ports.Envelope, f workAttachment, r io.Reader, limit int64, resp ports.WorkParticipantResponse) (ports.WorkParticipantResponse, bool) {
	format, ok := attachment.ExtractableFormat(f.ContentType)
	if !ok || format == attachment.FormatPlain {
		return resp, false
	}
	preview := attachment.AVPreview{Status: attachment.StatusUnsupported, Reason: "the source exceeds the document extraction limit"}
	if f.Bytes > 0 && f.Bytes <= attachment.MaxDocumentSourceBytes {
		raw, err := io.ReadAll(io.LimitReader(r, f.Bytes+1))
		switch {
		case err != nil || int64(len(raw)) != f.Bytes:
			preview.Status, preview.Reason = attachment.StatusUnreadable, "the stored document bytes could not be read"
		default:
			text, err := attachment.ExtractText(format, raw)
			if err != nil {
				preview.Status, preview.Reason = attachment.StatusUnreadable, attachment.UnreadableReason(err)
			} else {
				preview.Status, preview.Reason, text = attachment.Deliver(text, format)
				var cut bool
				preview.Text, cut = clipUTF8(text, int(limit))
				if cut {
					preview.Status = attachment.StatusPartial
					preview.Reason = strings.TrimSpace(preview.Reason + " Extracted text shortened to the remaining text budget.")
				}
			}
		}
	}
	return t.workFilePreview(ctx, env, f, preview, resp), true
}

func (t *WorkTurnFiles) workFilePreview(ctx context.Context, env ports.Envelope, f workAttachment, preview attachment.AVPreview, resp ports.WorkParticipantResponse) ports.WorkParticipantResponse {
	// A processing step may outlive the admitted Work source. Re-check the
	// current descriptor with a fresh request, never from an earlier receipt.
	if !t.workAttachmentCurrent(ctx, env, f) {
		return refuseWorkPreview(resp, "file_source_changed", "the Work core no longer confirms this attachment for the turn")
	}
	if preview.Text == "" && len(preview.JPEG) == 0 {
		resp = t.readWorkBinary(ctx, env, f, resp)
		if ctx.Err() != nil {
			return refuseWorkPreview(resp, "file_source_changed", "the attachment read was cancelled")
		}
		if preview.Reason != "" {
			resp.Message = strings.TrimSpace(resp.Message + " Extraction: " + preview.Reason)
		}
		return resp
	}
	if ctx.Err() != nil {
		return refuseWorkPreview(resp, "file_source_changed", "the attachment read was cancelled")
	}
	if len(preview.JPEG) != 0 {
		resp.Image = &ports.WorkParticipantImage{MIME: "image/jpeg", Data: preview.JPEG}
	}
	resp.Data, _ = json.Marshal(struct {
		Attachment workAttachment    `json:"attachment"`
		Status     attachment.Status `json:"content_status"`
		Reason     string            `json:"reason,omitempty"`
		Text       string            `json:"text,omitempty"`
	}{f, preview.Status, preview.Reason, preview.Text})
	return resp
}

func (t *WorkTurnFiles) workAttachmentCurrent(ctx context.Context, env ports.Envelope, old workAttachment) bool {
	if ctx.Err() != nil || t.caller == nil || env.Payload.WorkAttempt == nil {
		return false
	}
	id := uuid.NewString()
	args, _ := json.Marshal(workskillv1.ReadArgs{RequestID: id, Operation: readAttachmentOperation, SourceID: old.ID})
	resp, err := t.caller.ParticipantCall(ctx, workParticipantBinding(env), ports.WorkParticipantCall{RequestID: id, Operation: workskillv1.OperationRead, Args: args})
	var page workAttachmentPage
	return err == nil && resp.Status == string(workskillv1.StatusApplied) &&
		json.Unmarshal(resp.Data, &page) == nil && len(page.Attachments) == 1 && page.Attachments[0] == old
}

func refuseWorkPreview(resp ports.WorkParticipantResponse, code, message string) ports.WorkParticipantResponse {
	resp.Data, resp.Image = nil, nil
	return refuseWorkAttachment(resp, code, message)
}
