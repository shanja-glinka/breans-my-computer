package workapi

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// OpShellGate is the operation of the host worker that takes the folder of a work for the terminal (IMPL-071, D-143): it reserves the folder
// before the shell is created, confirms or settles the reserve, asks its state, and reports the shells the host found. It has its own reply
// shape, like the workspace operation.
const OpShellGate = "shell_gate"

// Actions of OpShellGate.
const (
	// ShellActionReserve takes the folder for a shell the host is about to create.
	ShellActionReserve = "reserve"
	// ShellActionSettle reports an outcome of a reserve: live, closed, cancelled or unknown.
	ShellActionSettle = "settle"
	// ShellActionState asks the state of a reserve.
	ShellActionState = "state"
	// ShellActionReport lists the tmux sessions of shells the host found; the core only adds missing live ones.
	ShellActionReport = "report"
)

// maxShellNames bounds the names of one report.
const maxShellNames = 64

// ShellGate is the scenario of the resources the operation uses. The scenario of package workruntime implements it.
type ShellGate interface {
	ShellReserve(ctx context.Context, workID, id, session, tmux string) (workruntime.ShellGrant, error)
	ShellSettle(ctx context.Context, workID, id, outcome string) (string, error)
	ShellState(ctx context.Context, workID, id string) (string, error)
	ShellReport(ctx context.Context, workID string, tmuxNames []string) error
}

// WorkFolderIndex resolves the container id Core gave a work to the work. The local store implements it.
type WorkFolderIndex interface {
	WorkByContainer(ctx context.Context, containerID string) (workID string, found bool, err error)
}

// ShellRequest is the payload of OpShellGate: the container id Core gave the work, the id of the reserve and the fields an action uses.
type ShellRequest struct {
	Action      string   `json:"action"`
	ContainerID string   `json:"containerId"`
	ID          string   `json:"id,omitempty"`
	Session     string   `json:"session,omitempty"`
	Tmux        string   `json:"tmux,omitempty"`
	Outcome     string   `json:"outcome,omitempty"`
	Names       []string `json:"names,omitempty"`
}

// ShellAnswer is the answer of OpShellGate: whether the folder is granted, the fixed word of a refusal, the generation of the resource the
// grant was made under and the state of the reserve now (empty when it is gone).
type ShellAnswer struct {
	Granted    bool   `json:"granted"`
	Reason     string `json:"reason,omitempty"`
	Generation int64  `json:"generation,omitempty"`
	State      string `json:"state,omitempty"`
}

// shellReply is the reply document of OpShellGate.
type shellReply struct {
	V     int           `json:"v"`
	Shell *ShellAnswer  `json:"shell,omitempty"`
	Error *workv1.Error `json:"error,omitempty"`
}

// shellAnswer answers OpShellGate and reports whether the request was one.
func (s *Server) shellAnswer(ctx context.Context, body []byte) ([]byte, bool) {
	var req workv1.Request
	if decodeEnvelope(body, &req) != nil || req.V != workv1.Version || req.Op != OpShellGate {
		return nil, false
	}
	bad := func() ([]byte, bool) {
		return encodeReply(shellReply{V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the payload does not fit the operation"}}), true
	}
	var p ShellRequest
	if err := decodeStrict(req.Payload, &p); err != nil || checkID(p.ContainerID) != nil || p.ContainerID == "" || len(p.Names) > maxShellNames ||
		checkID(p.ID) != nil || checkID(p.Session) != nil || checkID(p.Tmux) != nil {
		return bad()
	}
	if s.deps.Shells == nil || s.deps.WorkFolders == nil {
		return encodeReply(shellReply{V: workv1.Version, Error: &workv1.Error{Code: workv1.CodeInvalidRequest, Message: "the shell operation is not available"}}), true
	}
	workID, found, err := s.deps.WorkFolders.WorkByContainer(ctx, p.ContainerID)
	if err != nil {
		return encodeReply(shellReply{V: workv1.Version, Error: failure(err)}), true
	}
	if !found {
		return encodeReply(shellReply{V: workv1.Version, Shell: &ShellAnswer{Reason: workruntime.ShellWorkUnknown}}), true
	}
	var ans ShellAnswer
	switch p.Action {
	case ShellActionReserve:
		if p.ID == "" {
			return bad()
		}
		var g workruntime.ShellGrant
		g, err = s.deps.Shells.ShellReserve(ctx, workID, p.ID, p.Session, p.Tmux)
		ans = ShellAnswer{Granted: g.Granted, Reason: g.Reason, Generation: g.Generation, State: g.State}
	case ShellActionSettle:
		if p.ID == "" || p.Outcome == "" {
			return bad()
		}
		ans.State, err = s.deps.Shells.ShellSettle(ctx, workID, p.ID, p.Outcome)
		ans.Granted = ans.State == workstate.ShellLive || ans.State == workstate.ShellReserved
	case ShellActionState:
		if p.ID == "" {
			return bad()
		}
		ans.State, err = s.deps.Shells.ShellState(ctx, workID, p.ID)
		ans.Granted = ans.State == workstate.ShellLive || ans.State == workstate.ShellReserved
	case ShellActionReport:
		err = s.deps.Shells.ShellReport(ctx, workID, p.Names)
		ans.Granted = true
	default:
		return bad()
	}
	if err != nil {
		return encodeReply(shellReply{V: workv1.Version, Error: failure(err)}), true
	}
	return encodeReply(shellReply{V: workv1.Version, Shell: &ans}), true
}

// ShellGate asks the work core about the folder of a work for a shell (OpShellGate). A refusal of the protocol is a *RemoteError.
func (c *Client) ShellGate(ctx context.Context, req ShellRequest) (ShellAnswer, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return ShellAnswer{}, fmt.Errorf("encode request: %w", err)
	}
	body, err := json.Marshal(workv1.Request{V: workv1.Version, Op: OpShellGate, Payload: payload})
	if err != nil {
		return ShellAnswer{}, fmt.Errorf("encode request: %w", err)
	}
	raw, err := c.exchange(ctx, body)
	if err != nil {
		return ShellAnswer{}, err
	}
	var reply shellReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return ShellAnswer{}, fmt.Errorf("%w: %w", errBadAnswer, err)
	}
	if reply.V != workv1.Version {
		return ShellAnswer{}, errUnsupportedAnswer
	}
	if reply.Error != nil {
		return ShellAnswer{}, &RemoteError{Code: reply.Error.Code, Message: reply.Error.Message}
	}
	if reply.Shell == nil {
		return ShellAnswer{}, errBadAnswer
	}
	return *reply.Shell, nil
}
