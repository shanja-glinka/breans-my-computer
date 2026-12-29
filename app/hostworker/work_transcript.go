package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/speechv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// FileTranscripts owns local recognitions. A nil finish begins or joins one.
type FileTranscripts interface {
	FileTranscript(context.Context, string, string, *workv1.FileTranscript) (workv1.FileTranscript, error)
}

// SetTranscripts connects only the private socket and the local recogniser.
func (t *WorkFileTransfer) SetTranscripts(store FileTranscripts, voice VoiceRecognizer) {
	t.transcripts, t.voice = store, voice
}

func (t *WorkTurnFiles) transcribeFile(ctx, turn context.Context, env ports.Envelope, f workAttachment, resp ports.WorkParticipantResponse) ports.WorkParticipantResponse {
	unavailable := func() ports.WorkParticipantResponse {
		return refuseWorkPreview(resp, "file_unavailable", "The file or its local recognition is unavailable. Check list_attachments and try again.")
	}
	if t.transfer.transcripts == nil || t.transfer.voice == nil || f.Outbound || !attachment.IsAV(f.ContentType) || attachment.IsVideo(f.ContentType) || !t.workAttachmentCurrent(ctx, env, f) {
		return unavailable()
	}
	workID := env.Payload.WorkAttempt.WorkID
	result, err := t.transfer.transcripts.FileTranscript(ctx, workID, f.ID, nil)
	if err != nil {
		return unavailable()
	}
	if result.Lease != "" {
		type answer struct {
			text workv1.FileTranscript
			err  error
		}
		done := make(chan answer, 1)
		lease := result.Lease
		job, cancel := context.WithTimeout(turn, speechLimit)
		go func() {
			defer cancel()
			finish := t.localVoice(job, env, f)
			finish.Lease = lease
			clean, end := context.WithTimeout(context.WithoutCancel(job), 5*time.Second)
			defer end()
			text, err := t.transfer.transcripts.FileTranscript(clean, workID, f.ID, &finish)
			done <- answer{text, err}
		}()
		select {
		case <-ctx.Done():
			cancel()
			return unavailable()
		case <-time.After(voiceCallLimit):
			result = workv1.FileTranscript{State: "working"}
		case a := <-done:
			if a.err != nil {
				return unavailable()
			}
			result = a.text
		}
	}
	if result.State != "done" {
		note := voiceReason(result.State, result.Reason).Reason
		if result.State == "working" {
			note = "Recognition is still running. Repeat work_read with operation transcribe_audio and the same source_id."
		}
		return refuseWorkPreview(resp, "transcript_"+result.State, note)
	}
	if !t.workAttachmentCurrent(ctx, env, f) {
		return unavailable()
	}
	resp.Data, _ = json.Marshal(struct {
		Attachment workAttachment        `json:"attachment"`
		Transcript workv1.FileTranscript `json:"transcript"`
	}{f, result})
	return resp
}

func (t *WorkTurnFiles) localVoice(ctx context.Context, env ports.Envelope, f workAttachment) workv1.FileTranscript {
	failed := func(reason string) workv1.FileTranscript { return workv1.FileTranscript{Reason: reason} }
	r, ok, err := t.transfer.Reader(f.storeID())
	if err != nil || !ok {
		return failed("file_unavailable")
	}
	defer func() { _ = r.Close() }()
	data, err := io.ReadAll(io.LimitReader(r, f.Bytes+1))
	if err != nil || int64(len(data)) != f.Bytes {
		return failed("file_unavailable")
	}
	// Work has no remote grant. The voice_message profile supplies its duration ceiling.
	text, err := t.transfer.voice.Voice(ctx, data, "", 0, nil)
	switch {
	case errors.Is(err, ErrSpeechRecording):
		return failed("unreadable")
	case err != nil || len(text.Text) > speechv1.MaxVoiceTextBytes:
		return failed("recognition_failed")
	case text.Text == "":
		return failed("no_speech")
	case !t.workAttachmentCurrent(ctx, env, f):
		return failed("file_unavailable")
	}
	return workv1.FileTranscript{Text: text.Text, Language: text.Language, Model: text.Model, ProcessedMs: text.ProcessedMs}
}
