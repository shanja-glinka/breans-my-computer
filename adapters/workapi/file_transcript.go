package workapi

import (
	"context"
	"encoding/json"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// OpFileTranscript is private to the local worker and Work core.
const OpFileTranscript = "file_transcript"

type transcriptPayload struct {
	Phase  string                 `json:"phase"`
	FileID string                 `json:"file_id"`
	Finish *workv1.FileTranscript `json:"finish,omitempty"`
}

func (p transcriptPayload) valid() bool {
	return p.FileID != "" && (p.Phase == "begin" && p.Finish == nil ||
		p.Phase == "finish" && p.Finish != nil && p.Finish.Lease != "")
}

func (s *Server) fileTranscript(ctx context.Context, req workv1.Request) workv1.Response {
	var p transcriptPayload
	if s.deps.Transcripts == nil || req.WorkID == "" || req.CommandID != "" || req.Actor != "" || req.ChatID != "" || decodeStrict(req.Payload, &p) != nil || !p.valid() {
		return failed(workv1.CodeInvalidRequest, "select a work file and begin or finish its recognition")
	}
	out, err := s.deps.Transcripts.FileTranscript(ctx, req.WorkID, p.FileID, p.Finish)
	if err != nil {
		return failed(workv1.CodeInvalidRequest, "the file or the recognition lease is unavailable")
	}
	return workv1.Response{V: workv1.Version, Transcript: &out}
}

// FileTranscript asks for a local transcript or finishes a held recognition.
func (c *Client) FileTranscript(ctx context.Context, workID, fileID string, finish *workv1.FileTranscript) (workv1.FileTranscript, error) {
	p := transcriptPayload{Phase: "begin", FileID: fileID, Finish: finish}
	if finish != nil {
		p.Phase = "finish"
	}
	data, err := json.Marshal(p)
	if err != nil {
		return workv1.FileTranscript{}, err
	}
	resp, err := c.Do(ctx, workv1.Request{Op: OpFileTranscript, WorkID: workID, Payload: data})
	if err != nil {
		return workv1.FileTranscript{}, err
	}
	if resp.Error != nil {
		return workv1.FileTranscript{}, &RemoteError{Code: resp.Error.Code, Message: resp.Error.Message}
	}
	return *resp.Transcript, nil
}
