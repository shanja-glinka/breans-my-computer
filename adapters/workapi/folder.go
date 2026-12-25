package workapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// Operations that set and show the work folder the owner chose on this computer before the work exists (IMPL-067 B5,
// R3-5b). They have their own reply shape and are not commands of a work, so they are not part of package workv1.
const (
	// OpFolderSet stores the folder of a work id that is not registered; its payload names the path and the mode.
	OpFolderSet = "folder_set"
	// OpFolderShow returns the folder stored for the work named by work_id.
	OpFolderShow = "folder_show"
)

// CodeFolderWorkRegistered reports a folder set for a work that is registered already.
const CodeFolderWorkRegistered = "work_registered"

// FolderSetter stores the folder of a work that is not registered yet. The set-folder use case of package workruntime
// implements it.
type FolderSetter interface {
	Execute(ctx context.Context, req workruntime.FolderRequest) (workruntime.FolderView, error)
}

// FolderShower reads the folder stored for a work. The show-folder use case of package workruntime implements it.
type FolderShower interface {
	Execute(ctx context.Context, workID string) (workruntime.FolderView, error)
}

// folderPayload is the payload of OpFolderSet.
type folderPayload struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
}

// FolderAnswer is the folder of a work as the work core answers it. The path is the real path on this computer and is
// shown to its owner only; Found is false when no folder is stored.
type FolderAnswer struct {
	Found bool   `json:"found"`
	Path  string `json:"path,omitempty"`
	Mode  string `json:"mode,omitempty"`
}

// folderReply is the answer of the folder operations.
type folderReply struct {
	V      int           `json:"v"`
	Folder *FolderAnswer `json:"folder,omitempty"`
	Error  *workv1.Error `json:"error,omitempty"`
}

// folderAnswer answers the folder operations and reports whether the request was one. Every other request is left to
// answer, which refuses it as before.
func (s *Server) folderAnswer(ctx context.Context, body []byte) ([]byte, bool) {
	var req workv1.Request
	if decodeEnvelope(body, &req) != nil || req.V != workv1.Version || (req.Op != OpFolderSet && req.Op != OpFolderShow) {
		return nil, false
	}
	if checkIDs(req.WorkID, req.CommandID, req.Actor) != nil || req.WorkID == "" {
		return encodeReply(folderReply{V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "a field of the request is too long or is missing"}}), true
	}
	if req.Op == OpFolderShow {
		return s.folderShow(ctx, req), true
	}
	return s.folderSet(ctx, req), true
}

// folderSet runs OpFolderSet. The caller is the owner of the same OS user (the peer check of every connection); the
// folder goes through the check of a registration, and a refusal names a reason word and never a path.
func (s *Server) folderSet(ctx context.Context, req workv1.Request) []byte {
	var p folderPayload
	if err := decodeStrict(req.Payload, &p); err != nil || p.Path == "" || len(p.Path) > workspacePathBound {
		return encodeReply(folderReply{V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the payload does not fit the operation"}})
	}
	if s.deps.FolderSet == nil {
		return encodeReply(folderReply{V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the folder operation is not available"}})
	}
	got, err := s.deps.FolderSet.Execute(ctx, workruntime.FolderRequest{WorkID: req.WorkID, Path: p.Path, Mode: p.Mode})
	if err != nil {
		return encodeReply(folderReply{V: workv1.Version, Error: folderFailure(err)})
	}
	return encodeReply(folderReply{V: workv1.Version, Folder: &FolderAnswer{Found: got.Found, Path: got.Path, Mode: got.Mode}})
}

// folderShow runs OpFolderShow.
func (s *Server) folderShow(ctx context.Context, req workv1.Request) []byte {
	if s.deps.FolderShow == nil {
		return encodeReply(folderReply{V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the folder operation is not available"}})
	}
	got, err := s.deps.FolderShow.Execute(ctx, req.WorkID)
	if err != nil {
		return encodeReply(folderReply{V: workv1.Version, Error: failure(err)})
	}
	return encodeReply(folderReply{V: workv1.Version, Folder: &FolderAnswer{Found: got.Found, Path: got.Path, Mode: got.Mode}})
}

// folderFailure maps an error of the set-folder use case to a protocol error with a fixed sentence.
func folderFailure(err error) *workv1.Error {
	if fe, ok := errors.AsType[*workruntime.FolderError](err); ok {
		return &workv1.Error{Code: CodeWorkspaceUnusable, Message: "the work folder is refused: " + fe.Reason}
	}
	if errors.Is(err, workruntime.ErrFolderWorkRegistered) {
		return &workv1.Error{Code: CodeFolderWorkRegistered, Message: "the work is registered; change its folder with a registration (register --assembly --workspace)"}
	}
	return failure(err)
}

// SetFolder asks the work core to store the folder the owner chose for a work id that is not registered yet. A refusal
// is a *RemoteError whose message names a reason word and no path.
func (c *Client) SetFolder(ctx context.Context, workID, path, mode string) (FolderAnswer, error) {
	payload, err := json.Marshal(folderPayload{Path: path, Mode: mode})
	if err != nil {
		return FolderAnswer{}, fmt.Errorf("encode request: %w", err)
	}
	return c.folder(ctx, workv1.Request{V: workv1.Version, Op: OpFolderSet, WorkID: workID, Payload: payload})
}

// ShowFolder asks the work core for the folder stored for a work. A work with none answers Found false.
func (c *Client) ShowFolder(ctx context.Context, workID string) (FolderAnswer, error) {
	return c.folder(ctx, workv1.Request{V: workv1.Version, Op: OpFolderShow, WorkID: workID})
}

// folder sends one folder request and decodes its own reply shape.
func (c *Client) folder(ctx context.Context, req workv1.Request) (FolderAnswer, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return FolderAnswer{}, fmt.Errorf("encode request: %w", err)
	}
	raw, err := c.exchange(ctx, body)
	if err != nil {
		return FolderAnswer{}, err
	}
	var reply folderReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return FolderAnswer{}, fmt.Errorf("%w: %w", errBadAnswer, err)
	}
	if reply.V != workv1.Version {
		return FolderAnswer{}, errUnsupportedAnswer
	}
	if reply.Error != nil {
		return FolderAnswer{}, &RemoteError{Code: reply.Error.Code, Message: reply.Error.Message}
	}
	if reply.Folder == nil {
		return FolderAnswer{}, errBadAnswer
	}
	return *reply.Folder, nil
}
