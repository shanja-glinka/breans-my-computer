package workapi

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The two operations of the files of the messages of a work (IMPL-071 P7, stage 4). The host worker of this computer, which holds the
// file store, asks which files the core still waits for and tells it the outcome of each; the core keeps the state of the file in the
// journal of the work, and the bytes stay in the store.
const (
	// OpPendingFiles lists the files, of every registered work, whose bytes the computer has not confirmed. It takes no work id and no
	// payload; the answer holds at most workv1.MaxPendingFiles of them, the oldest first.
	OpPendingFiles = "pending_files"
	// OpSettleFile records the outcome of the transfer of one file: the work id names the work, the command id the call, and the
	// payload the file and the outcome.
	OpSettleFile = "settle_file"
	// OpPendingOutFiles lists the files agents attached to their own texts that Core has not confirmed yet, with the facts the upload
	// must match; it takes no arguments (IMPL-071 P7, stage 5).
	OpPendingOutFiles = "pending_out_files"
	// OpSettleOutFile records whether Core holds the bytes of one file of an agent's text: the payload names the file and the outcome.
	OpSettleOutFile = "settle_out_file"
	// OpKnownFiles lists every file the core has a record of, of every registered work, with whether its transfer is settled; it takes
	// no arguments. The store of the computer sweeps by it: a file it has no record of is an orphan, and only a settled one may be given up.
	OpKnownFiles = "known_files"
)

// settleActor is who a settled file is recorded for: the host of this computer, a service actor, not a person.
const settleActor = "host:files"

// settlePayload is the payload of OpSettleFile.
type settlePayload struct {
	FileID    string `json:"file_id"`
	Delivered bool   `json:"delivered,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// pendingFiles runs OpPendingFiles.
func (s *Server) pendingFiles(ctx context.Context, req workv1.Request) workv1.Response {
	if req.WorkID != "" || req.CommandID != "" || req.Actor != "" || len(req.Payload) != 0 {
		return failed(workv1.CodeInvalidRequest, "pending_files takes no arguments")
	}
	ids, err := s.deps.Catalog.Works(ctx)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	var out []workv1.PendingFile
	for _, id := range ids {
		state, err := s.deps.States.Load(ctx, id)
		if err != nil {
			return workv1.Response{V: workv1.Version, Error: failure(err)}
		}
		for _, f := range state.PendingFiles() {
			out = append(out, workv1.PendingFile{WorkID: id, FileID: f.ID, MessageID: f.MessageID, Bytes: f.Bytes, SHA256: f.SHA256})
			if len(out) >= workv1.MaxPendingFiles {
				return workv1.Response{V: workv1.Version, Files: out}
			}
		}
	}
	return workv1.Response{V: workv1.Version, Files: out}
}

// settleFile runs OpSettleFile.
func (s *Server) settleFile(ctx context.Context, req workv1.Request) workv1.Response {
	var p settlePayload
	if err := decodeStrict(req.Payload, &p); err != nil || req.WorkID == "" || req.CommandID == "" || checkReason(p.Reason) != nil {
		return failed(workv1.CodeInvalidRequest, "the payload does not fit the operation")
	}
	res, err := s.deps.Commands.Execute(ctx, workruntime.CommandRequest{
		WorkID: req.WorkID, CommandID: req.CommandID, Actor: settleActor, Origin: threadcore.OriginSystem,
		Op: work.SettleFileInput{FileID: p.FileID, Delivered: p.Delivered, Reason: p.Reason},
	})
	return commandReply(res, err, commandPayload{})
}

// knownFiles runs OpKnownFiles.
func (s *Server) knownFiles(ctx context.Context, req workv1.Request) workv1.Response {
	if req.WorkID != "" || req.CommandID != "" || req.Actor != "" || len(req.Payload) != 0 {
		return failed(workv1.CodeInvalidRequest, "known_files takes no arguments")
	}
	ids, err := s.deps.Catalog.Works(ctx)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	var out []workv1.KnownFile
	for _, id := range ids {
		state, err := s.deps.States.Load(ctx, id)
		if err != nil {
			return workv1.Response{V: workv1.Version, Error: failure(err)}
		}
		for _, f := range state.Files {
			out = append(out, workv1.KnownFile{WorkID: id, FileID: f.ID, Settled: f.State != work.FilePending})
		}
		for _, f := range state.OutFiles {
			out = append(out, workv1.KnownFile{WorkID: id, FileID: f.ID, Settled: f.State != work.OutFileAnnounced})
		}
		if len(out) > workv1.MaxKnownFiles {
			return failed(workv1.CodeInvalidRequest, "too many files to list")
		}
	}
	return workv1.Response{V: workv1.Version, Known: out}
}

// KnownFiles asks the work core which files it has a record of (OpKnownFiles).
func (c *Client) KnownFiles(ctx context.Context) ([]workv1.KnownFile, error) {
	resp, err := c.Do(ctx, workv1.Request{Op: OpKnownFiles})
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, &RemoteError{Code: resp.Error.Code, Message: resp.Error.Message}
	}
	return resp.Known, nil
}

// settleOutPayload is the payload of OpSettleOutFile.
type settleOutPayload struct {
	FileID string `json:"file_id"`
	Stored bool   `json:"stored,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// pendingOutFiles runs OpPendingOutFiles.
func (s *Server) pendingOutFiles(ctx context.Context, req workv1.Request) workv1.Response {
	if req.WorkID != "" || req.CommandID != "" || req.Actor != "" || len(req.Payload) != 0 {
		return failed(workv1.CodeInvalidRequest, "pending_out_files takes no arguments")
	}
	ids, err := s.deps.Catalog.Works(ctx)
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	var out []workv1.PendingOutFile
	for _, id := range ids {
		state, err := s.deps.States.Load(ctx, id)
		if err != nil {
			return workv1.Response{V: workv1.Version, Error: failure(err)}
		}
		for _, f := range state.PendingOutFiles() {
			p := workv1.PendingOutFile{WorkID: id, FileID: f.ID, Bytes: f.Bytes, SHA256: f.SHA256}
			if f.SourceID != "" {
				// A file attached by id has no bytes of its own: it follows its source, whose state is told here.
				p.SourceID, p.SourceState = f.SourceID, string(state.OutFileSourceState(f))
			}
			out = append(out, p)
			if len(out) >= workv1.MaxPendingFiles {
				return workv1.Response{V: workv1.Version, OutFiles: out}
			}
		}
	}
	return workv1.Response{V: workv1.Version, OutFiles: out}
}

// settleOutFile runs OpSettleOutFile.
func (s *Server) settleOutFile(ctx context.Context, req workv1.Request) workv1.Response {
	var p settleOutPayload
	if err := decodeStrict(req.Payload, &p); err != nil || req.WorkID == "" || req.CommandID == "" || checkReason(p.Reason) != nil {
		return failed(workv1.CodeInvalidRequest, "the payload does not fit the operation")
	}
	res, err := s.deps.Commands.Execute(ctx, workruntime.CommandRequest{
		WorkID: req.WorkID, CommandID: req.CommandID, Actor: settleActor, Origin: threadcore.OriginSystem,
		Op: work.SettleOutFileInput{FileID: p.FileID, Stored: p.Stored, Reason: p.Reason},
	})
	return commandReply(res, err, commandPayload{})
}

// PendingOutFiles asks the work core which files of the texts of its agents Core has not confirmed yet (OpPendingOutFiles).
func (c *Client) PendingOutFiles(ctx context.Context) ([]workv1.PendingOutFile, error) {
	resp, err := c.Do(ctx, workv1.Request{Op: OpPendingOutFiles})
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, &RemoteError{Code: resp.Error.Code, Message: resp.Error.Message}
	}
	return resp.OutFiles, nil
}

// SettleOutFile tells the work core whether Core holds the bytes of a file of an agent's text: stored, or failed with a reason of the
// closed list of the platform. commandID names the call, so a repeat returns the receipt of the first.
func (c *Client) SettleOutFile(ctx context.Context, workID, commandID, fileID string, stored bool, reason string) error {
	payload, err := json.Marshal(settleOutPayload{FileID: fileID, Stored: stored, Reason: reason})
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}
	resp, err := c.Do(ctx, workv1.Request{Op: OpSettleOutFile, WorkID: workID, CommandID: commandID, Payload: payload})
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return &RemoteError{Code: resp.Error.Code, Message: resp.Error.Message}
	}
	return nil
}

// PendingFiles asks the work core which files of the messages of its works the computer has not confirmed yet (OpPendingFiles).
func (c *Client) PendingFiles(ctx context.Context) ([]workv1.PendingFile, error) {
	resp, err := c.Do(ctx, workv1.Request{Op: OpPendingFiles})
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, &RemoteError{Code: resp.Error.Code, Message: resp.Error.Message}
	}
	return resp.Files, nil
}

// SettleFile tells the work core the outcome of the transfer of a file of a message: delivered, or failed with a reason of the
// closed list of the platform. commandID names the call, so a repeat returns the receipt of the first.
func (c *Client) SettleFile(ctx context.Context, workID, commandID, fileID string, delivered bool, reason string) error {
	payload, err := json.Marshal(settlePayload{FileID: fileID, Delivered: delivered, Reason: reason})
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}
	resp, err := c.Do(ctx, workv1.Request{Op: OpSettleFile, WorkID: workID, CommandID: commandID, Payload: payload})
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return &RemoteError{Code: resp.Error.Code, Message: resp.Error.Message}
	}
	return nil
}
