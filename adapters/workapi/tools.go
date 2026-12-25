package workapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// OpTools is the operation of the terminal command `workcore tools` (IMPL-070 B5a, D-129 item 3): the owner lists the tools of the
// roles on this computer and allows or refuses the exact command. Only the owner of this OS user reaches the socket, and the site
// has no way to it, so a permission is given on the computer itself.
const OpTools = "tools"

// Verbs of OpTools.
const (
	ToolsList   = "list"
	ToolsAllow  = "allow"
	ToolsRefuse = "refuse"
)

// ToolAdmin is the use case of the operation.
type ToolAdmin interface {
	List(ctx context.Context, workID string) ([]workruntime.ToolView, error)
	Decide(ctx context.Context, digest string, allow bool) (string, error)
}

// ToolsRequest is the request of OpTools.
type ToolsRequest struct {
	V      int    `json:"v"`
	Op     string `json:"op"`
	Verb   string `json:"verb"`
	WorkID string `json:"work_id,omitempty"`
	Digest string `json:"digest,omitempty"`
}

// ToolRow is one tool in the answer of OpTools.
type ToolRow struct {
	WorkID       string `json:"work_id"`
	Role         string `json:"role"`
	Name         string `json:"name"`
	Purpose      string `json:"purpose"`
	Command      string `json:"command"`
	ChangesState bool   `json:"changes_state"`
	State        string `json:"state"`
	Digest       string `json:"digest"`
}

// ToolsAnswer is the answer of OpTools: the tools of a list, or the fingerprint a decision was recorded for.
type ToolsAnswer struct {
	Tools  []ToolRow `json:"tools,omitempty"`
	Digest string    `json:"digest,omitempty"`
}

type toolsReply struct {
	V      int           `json:"v"`
	Answer *ToolsAnswer  `json:"answer,omitempty"`
	Error  *workv1.Error `json:"error,omitempty"`
}

func (s *Server) toolsAnswer(ctx context.Context, body []byte) ([]byte, bool) {
	var probe struct {
		Op string `json:"op"`
	}
	if json.Unmarshal(body, &probe) != nil || probe.Op != OpTools {
		return nil, false
	}
	var req ToolsRequest
	if err := decodeStrict(body, &req); err != nil || req.V != workv1.Version || (req.Verb != ToolsList && req.Verb != ToolsAllow && req.Verb != ToolsRefuse) || len(req.WorkID) > workv1.MaxIDBytes || len(req.Digest) > 128 {
		return encodeReply(toolsReply{V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the request does not fit the operation"}}), true
	}
	if s.deps.Tools == nil {
		return encodeReply(toolsReply{V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the tools operation is not available"}}), true
	}
	if req.Verb == ToolsList {
		views, err := s.deps.Tools.List(ctx, req.WorkID)
		if err != nil {
			return encodeReply(toolsReply{V: workv1.Version, Error: failure(err)}), true
		}
		rows := make([]ToolRow, 0, len(views))
		for _, v := range views {
			rows = append(rows, ToolRow{WorkID: v.WorkID, Role: v.Role, Name: v.Name, Purpose: v.Purpose, Command: v.Command, ChangesState: v.ChangesState, State: v.State, Digest: v.Digest})
		}
		return encodeReply(toolsReply{V: workv1.Version, Answer: &ToolsAnswer{Tools: rows}}), true
	}
	digest, err := s.deps.Tools.Decide(ctx, req.Digest, req.Verb == ToolsAllow)
	if errors.Is(err, workruntime.ErrToolUnknown) {
		return encodeReply(toolsReply{V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: err.Error()}}), true
	}
	if err != nil {
		return encodeReply(toolsReply{V: workv1.Version, Error: failure(err)}), true
	}
	return encodeReply(toolsReply{V: workv1.Version, Answer: &ToolsAnswer{Digest: digest}}), true
}

// Tools asks the work core for the tools of the roles on this computer, all of them or those of one work.
func (c *Client) Tools(ctx context.Context, workID string) ([]ToolRow, error) {
	answer, err := c.toolsExchange(ctx, ToolsRequest{V: workv1.Version, Op: OpTools, Verb: ToolsList, WorkID: workID})
	return answer.Tools, err
}

// DecideTool asks the work core to record that the owner allowed (or refused) the tool with the fingerprint or the prefix of one,
// and returns the full fingerprint.
func (c *Client) DecideTool(ctx context.Context, digest string, allow bool) (string, error) {
	verb := ToolsRefuse
	if allow {
		verb = ToolsAllow
	}
	answer, err := c.toolsExchange(ctx, ToolsRequest{V: workv1.Version, Op: OpTools, Verb: verb, Digest: digest})
	return answer.Digest, err
}

func (c *Client) toolsExchange(ctx context.Context, req ToolsRequest) (ToolsAnswer, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return ToolsAnswer{}, fmt.Errorf("encode request: %w", err)
	}
	raw, err := c.exchange(ctx, body)
	if err != nil {
		return ToolsAnswer{}, err
	}
	var reply toolsReply
	if err := decodeStrict(raw, &reply); err != nil {
		return ToolsAnswer{}, fmt.Errorf("%w: %w", errBadParticipantAnswer, err)
	}
	if reply.V != workv1.Version {
		return ToolsAnswer{}, errUnsupportedAnswer
	}
	if reply.Error != nil {
		return ToolsAnswer{}, &RemoteError{Code: reply.Error.Code, Message: reply.Error.Message}
	}
	if reply.Answer == nil {
		return ToolsAnswer{}, errBadParticipantAnswer
	}
	return *reply.Answer, nil
}
